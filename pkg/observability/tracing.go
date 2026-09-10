package observability

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

const (
	defaultExportTimeout = 10 * time.Second
	defaultBatchTimeout  = 5 * time.Second
	defaultFlushTimeout  = 5 * time.Second
	defaultSampleRatio   = 0.1
)

var (
	ErrTracingServiceNameRequired = errors.New("OpenTelemetry service name is required")
	ErrTracingEndpointRequired    = errors.New("OpenTelemetry OTLP endpoint is required when tracing is enabled")
	ErrTracingEndpointInvalid     = errors.New("OpenTelemetry OTLP endpoint is invalid")
	ErrTracingExporterInit        = errors.New("OpenTelemetry OTLP exporter initialization failed")
	ErrTracingEnabledInvalid      = errors.New("OpenTelemetry tracing enabled flag is invalid")
	ErrTracingProtocolUnsupported = errors.New("OpenTelemetry OTLP protocol is unsupported")
	ErrTracingSampleRatioInvalid  = errors.New("OpenTelemetry trace sample ratio is invalid")
)

type TracingConfig struct {
	Enabled     bool
	ServiceName string
	Version     string
	Environment string
	Endpoint    string
	SampleRatio float64
}

type ShutdownTracing func(context.Context) error

// LoadTracingConfigFromEnv resolves the small, shared tracing contract used by
// every Livento process. Secrets in OTEL_EXPORTER_OTLP_HEADERS remain owned by
// the exporter SDK and are intentionally never copied into this config.
func LoadTracingConfigFromEnv(serviceName, version string) (TracingConfig, error) {
	enabled, err := parseTracingEnabled(os.Getenv("OTEL_TRACING_ENABLED"))
	if err != nil {
		return TracingConfig{}, err
	}

	protocol := strings.ToLower(strings.TrimSpace(os.Getenv("OTEL_EXPORTER_OTLP_PROTOCOL")))
	if protocol == "" {
		protocol = "http/protobuf"
	}
	if enabled && protocol != "http/protobuf" {
		return TracingConfig{}, fmt.Errorf("%w: %s", ErrTracingProtocolUnsupported, protocol)
	}

	sampleRatio, err := parseSampleRatio(os.Getenv("OTEL_TRACE_SAMPLE_RATIO"))
	if err != nil {
		return TracingConfig{}, err
	}

	return TracingConfig{
		Enabled:     enabled,
		ServiceName: strings.TrimSpace(serviceName),
		Version:     fallbackValue(os.Getenv("OTEL_SERVICE_VERSION"), version),
		Environment: fallbackValue(os.Getenv("OTEL_DEPLOYMENT_ENVIRONMENT"), os.Getenv("APP_ENV")),
		Endpoint: resolveTraceEndpoint(
			os.Getenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT"),
			os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT"),
		),
		SampleRatio: sampleRatio,
	}, nil
}

// BootstrapTracing initializes tracing from the process environment and returns
// a bounded flush function suitable for defer in main. Invalid enabled
// configurations fail closed instead of silently dropping production traces.
func BootstrapTracing(ctx context.Context, serviceName, version string) (func() error, error) {
	cfg, err := LoadTracingConfigFromEnv(serviceName, version)
	if err != nil {
		return nil, err
	}

	initCtx, cancelInit := context.WithTimeout(ctx, defaultExportTimeout)
	shutdown, err := InitTracing(initCtx, cfg)
	cancelInit()
	if err != nil {
		return nil, err
	}

	return func() error {
		shutdownCtx, cancelShutdown := context.WithTimeout(context.Background(), defaultFlushTimeout)
		defer cancelShutdown()
		return shutdown(shutdownCtx)
	}, nil
}

func InitTracing(ctx context.Context, cfg TracingConfig) (ShutdownTracing, error) {
	serviceName := strings.TrimSpace(cfg.ServiceName)
	if serviceName == "" {
		return nil, ErrTracingServiceNameRequired
	}

	// Trace context is propagated even when export is disabled so a service can
	// join an upstream trace later without propagating tenant/user baggage to
	// external providers.
	otel.SetTextMapPropagator(propagation.TraceContext{})
	if !cfg.Enabled {
		return func(context.Context) error { return nil }, nil
	}

	if err := validateOTLPEndpoint(cfg.Endpoint); err != nil {
		return nil, err
	}
	exporterCtx, cancelExporter := context.WithTimeout(ctx, defaultExportTimeout)
	exporter, err := otlptracehttp.New(
		exporterCtx,
		otlptracehttp.WithEndpointURL(strings.TrimSpace(cfg.Endpoint)),
	)
	cancelExporter()
	if err != nil {
		return nil, ErrTracingExporterInit
	}

	serviceResource, err := resource.Merge(
		resource.Default(),
		resource.NewSchemaless(
			attribute.String("service.name", serviceName),
			attribute.String("service.version", fallbackValue(cfg.Version, "dev")),
			attribute.String("deployment.environment.name", fallbackValue(cfg.Environment, "development")),
		),
	)
	if err != nil {
		return nil, fmt.Errorf("build OpenTelemetry resource: %w", err)
	}

	provider := sdktrace.NewTracerProvider(
		sdktrace.WithBatcher(exporter, sdktrace.WithBatchTimeout(defaultBatchTimeout)),
		sdktrace.WithResource(serviceResource),
		sdktrace.WithSampler(sdktrace.ParentBased(sdktrace.TraceIDRatioBased(normalizeSampleRatio(cfg.SampleRatio)))),
	)
	otel.SetTracerProvider(provider)
	return provider.Shutdown, nil
}

func validateOTLPEndpoint(raw string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ErrTracingEndpointRequired
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return ErrTracingEndpointInvalid
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return ErrTracingEndpointInvalid
	}
	return nil
}

func normalizeSampleRatio(value float64) float64 {
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return 0
	}
	if value < 0 {
		return 0
	}
	if value > 1 {
		return 1
	}
	return value
}

func parseTracingEnabled(raw string) (bool, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return false, nil
	}
	value, err := strconv.ParseBool(raw)
	if err != nil {
		return false, ErrTracingEnabledInvalid
	}
	return value, nil
}

func parseSampleRatio(raw string) (float64, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return defaultSampleRatio, nil
	}
	value, err := strconv.ParseFloat(raw, 64)
	if err != nil || math.IsNaN(value) || math.IsInf(value, 0) || value < 0 || value > 1 {
		return 0, ErrTracingSampleRatioInvalid
	}
	return value, nil
}

func resolveTraceEndpoint(traceEndpoint, baseEndpoint string) string {
	if traceEndpoint = strings.TrimSpace(traceEndpoint); traceEndpoint != "" {
		return traceEndpoint
	}
	if baseEndpoint = strings.TrimSpace(baseEndpoint); baseEndpoint != "" {
		// OTEL_EXPORTER_OTLP_ENDPOINT is a base URL. OTLP/HTTP requires the
		// signal path to be appended, while the traces-specific variable is
		// already a complete URL and is returned unchanged above.
		return strings.TrimRight(baseEndpoint, "/") + "/v1/traces"
	}
	return ""
}

func fallbackValue(value, fallback string) string {
	if value = strings.TrimSpace(value); value != "" {
		return value
	}
	return fallback
}
