package observability

import (
	"context"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
)

func TestInitTracingDisabledDoesNotRequireEndpoint(t *testing.T) {
	shutdown, err := InitTracing(context.Background(), TracingConfig{ServiceName: "test-service"})
	if err != nil {
		t.Fatal(err)
	}
	if err := shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestInitTracingRequiresSafeEndpointWhenEnabled(t *testing.T) {
	for _, testCase := range []struct {
		endpoint string
		want     error
	}{
		{"", ErrTracingEndpointRequired},
		{"ftp://collector:4318", ErrTracingEndpointInvalid},
		{"https://token@collector.example", ErrTracingEndpointInvalid},
		{"https://collector.example?token=secret", ErrTracingEndpointInvalid},
	} {
		_, err := InitTracing(context.Background(), TracingConfig{
			Enabled: true, ServiceName: "test-service", Endpoint: testCase.endpoint,
		})
		if !errors.Is(err, testCase.want) {
			t.Fatalf("endpoint %q error = %v", testCase.endpoint, err)
		}
	}
}

func TestInitTracingExportsSpanOverOTLPHTTP(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/traces" {
			t.Errorf("path = %q", r.URL.Path)
		}
		if !strings.Contains(strings.ToLower(r.Header.Get("Content-Type")), "application/x-protobuf") {
			t.Errorf("content type = %q", r.Header.Get("Content-Type"))
		}
		requests.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", server.URL)
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "")
	shutdown, err := InitTracing(context.Background(), TracingConfig{
		Enabled: true, ServiceName: "test-service", Version: "test", Environment: "test",
		Endpoint: server.URL + "/v1/traces", SampleRatio: 1,
	})
	if err != nil {
		t.Fatal(err)
	}

	_, span := otel.Tracer("livento-test").Start(context.Background(), "test-span")
	span.End()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := shutdown(shutdownCtx); err != nil {
		t.Fatal(err)
	}
	if requests.Load() != 1 {
		t.Fatalf("OTLP requests = %d", requests.Load())
	}
}

func TestNormalizeSampleRatioIsBounded(t *testing.T) {
	if normalizeSampleRatio(-1) != 0 || normalizeSampleRatio(2) != 1 || normalizeSampleRatio(0.25) != 0.25 ||
		normalizeSampleRatio(math.NaN()) != 0 || normalizeSampleRatio(math.Inf(1)) != 0 {
		t.Fatal("sample ratio was not bounded")
	}
}

func TestLoadTracingConfigFromEnvDefaultsToDisabledPropagation(t *testing.T) {
	t.Setenv("OTEL_TRACING_ENABLED", "")
	t.Setenv("OTEL_EXPORTER_OTLP_PROTOCOL", "")
	t.Setenv("OTEL_TRACE_SAMPLE_RATIO", "")
	t.Setenv("OTEL_SERVICE_VERSION", "")
	t.Setenv("OTEL_DEPLOYMENT_ENVIRONMENT", "")
	t.Setenv("APP_ENV", "test")

	cfg, err := LoadTracingConfigFromEnv("test-service", "build-1")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Enabled || cfg.ServiceName != "test-service" || cfg.Version != "build-1" ||
		cfg.Environment != "test" || cfg.SampleRatio != defaultSampleRatio {
		t.Fatalf("config = %#v", cfg)
	}
}

func TestLoadTracingConfigFromEnvPrefersTraceEndpointAndResourceOverrides(t *testing.T) {
	t.Setenv("OTEL_TRACING_ENABLED", "true")
	t.Setenv("OTEL_EXPORTER_OTLP_PROTOCOL", "http/protobuf")
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "https://collector.example")
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "https://collector.example/custom/v1/traces")
	t.Setenv("OTEL_TRACE_SAMPLE_RATIO", "0.25")
	t.Setenv("OTEL_SERVICE_VERSION", "release-9")
	t.Setenv("OTEL_DEPLOYMENT_ENVIRONMENT", "staging")

	cfg, err := LoadTracingConfigFromEnv("test-service", "dev")
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Enabled || cfg.Endpoint != "https://collector.example/custom/v1/traces" ||
		cfg.Version != "release-9" || cfg.Environment != "staging" || cfg.SampleRatio != 0.25 {
		t.Fatalf("config = %#v", cfg)
	}
}

func TestLoadTracingConfigFromEnvAppendsSignalPathToBaseEndpoint(t *testing.T) {
	t.Setenv("OTEL_TRACING_ENABLED", "true")
	t.Setenv("OTEL_EXPORTER_OTLP_PROTOCOL", "http/protobuf")
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "https://collector.example/otlp/")
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "")

	cfg, err := LoadTracingConfigFromEnv("test-service", "dev")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Endpoint != "https://collector.example/otlp/v1/traces" {
		t.Fatalf("endpoint = %q", cfg.Endpoint)
	}
}

func TestLoadTracingConfigFromEnvRejectsUnsafeEnabledConfiguration(t *testing.T) {
	tests := []struct {
		name     string
		enabled  string
		protocol string
		ratio    string
		want     error
	}{
		{name: "enabled", enabled: "sometimes", protocol: "http/protobuf", ratio: "0.1", want: ErrTracingEnabledInvalid},
		{name: "protocol", enabled: "true", protocol: "grpc", ratio: "0.1", want: ErrTracingProtocolUnsupported},
		{name: "ratio text", enabled: "true", protocol: "http/protobuf", ratio: "all", want: ErrTracingSampleRatioInvalid},
		{name: "ratio range", enabled: "true", protocol: "http/protobuf", ratio: "1.1", want: ErrTracingSampleRatioInvalid},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			t.Setenv("OTEL_TRACING_ENABLED", testCase.enabled)
			t.Setenv("OTEL_EXPORTER_OTLP_PROTOCOL", testCase.protocol)
			t.Setenv("OTEL_TRACE_SAMPLE_RATIO", testCase.ratio)
			_, err := LoadTracingConfigFromEnv("test-service", "dev")
			if !errors.Is(err, testCase.want) {
				t.Fatalf("error = %v, want %v", err, testCase.want)
			}
		})
	}
}
