package contract

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestEveryRuntimeProcessBootstrapsSharedTracing(t *testing.T) {
	repositoryRoot := filepath.Join("..", "..")
	services := []string{
		"auth-service",
		"tenant-service",
		"ai-host-service",
		"stream-service",
		"platform-connector-service",
		"ai-connector-service",
		"realtime-gateway",
		"usage-service",
		"analytics-service",
		"moderation-service",
		"audit-service",
		"customer-service",
		"ai-publisher-agent",
	}

	for _, service := range services {
		mainSource := readContractFile(t, filepath.Join(repositoryRoot, "cmd", service, "main.go"))
		if !strings.Contains(mainSource, "BootstrapTracing(") {
			t.Errorf("%s does not initialize shared OpenTelemetry tracing", service)
		}
		if service == "ai-publisher-agent" {
			continue
		}
		if !strings.Contains(mainSource, "httpserver.Run(") && !strings.Contains(mainSource, "httpserver.InstrumentHandler(") {
			t.Errorf("%s does not instrument its final HTTP handler", service)
		}
	}
}

func TestObservabilityDeploymentsArePrivateBufferedAndPrivacyFiltered(t *testing.T) {
	repositoryRoot := filepath.Join("..", "..")
	localCompose := readContractFile(t, filepath.Join(repositoryRoot, "deployments", "observability", "compose.yaml"))
	for _, required := range []string{
		"otel/opentelemetry-collector-contrib:0.156.0",
		"grafana/tempo:2.10.7",
		"grafana/grafana:13.1.0",
		"127.0.0.1:${OTEL_COLLECTOR_HTTP_PORT:-4318}:4318",
		"external: true",
	} {
		if !strings.Contains(localCompose, required) {
			t.Errorf("local observability compose is missing %q", required)
		}
	}
	if strings.Contains(localCompose, ":latest") {
		t.Error("observability images must be pinned and must not use :latest")
	}
	if !strings.Contains(localCompose, "otel/opentelemetry-collector-contrib:0.156.0@sha256:") {
		t.Error("local Collector image must be pinned by tag and digest")
	}

	localCollector := readContractFile(t, filepath.Join(repositoryRoot, "deployments", "observability", "otel-collector.local.yaml"))
	for _, required := range []string{
		"memory_limiter:",
		"attributes/privacy:",
		"key: tenant_id",
		"key: user.email",
		"key: db.statement",
		"sending_queue:",
		"storage: file_storage",
		"create_directory: true",
		"retry_on_failure:",
	} {
		if !strings.Contains(localCollector, required) {
			t.Errorf("local collector is missing %q", required)
		}
	}

	awsCollectorManifest := readContractFile(t, filepath.Join(repositoryRoot, "deployments", "k8s-overlays", "aws-observability", "collector.yaml"))
	for _, required := range []string{
		"public.ecr.aws/aws-observability/aws-otel-collector:v0.49.0",
		"serviceAccountName: livento-otel-collector",
		"readOnlyRootFilesystem: true",
		"minAvailable: 1",
	} {
		if !strings.Contains(awsCollectorManifest, required) {
			t.Errorf("AWS collector overlay is missing %q", required)
		}
	}
	if !strings.Contains(awsCollectorManifest, "public.ecr.aws/aws-observability/aws-otel-collector:v0.49.0@sha256:") {
		t.Error("AWS Collector image must be pinned by tag and digest")
	}
	awsCollectorConfig := readContractFile(t, filepath.Join(repositoryRoot, "deployments", "k8s-overlays", "aws-observability", "otel-collector.xray.yaml"))
	for _, required := range []string{"awsxray:", "index_all_attributes: false", "attributes/privacy:", "memory_limiter:", "batch:"} {
		if !strings.Contains(awsCollectorConfig, required) {
			t.Errorf("AWS collector configuration is missing %q", required)
		}
	}

	ecsCollector := readContractFile(t, filepath.Join(repositoryRoot, "deployments", "observability", "aws", "ecs-collector.xray.yaml"))
	for _, required := range []string{
		"attributes/privacy:",
		"index_all_attributes: false",
		"region: ${env:AWS_REGION}",
	} {
		if !strings.Contains(ecsCollector, required) {
			t.Errorf("ECS Collector configuration is missing %q", required)
		}
	}

	ecsSidecar := readContractFile(t, filepath.Join(repositoryRoot, "deployments", "observability", "aws", "ecs-adot-sidecar.container-definition.json"))
	for _, required := range []string{
		"public.ecr.aws/aws-observability/aws-otel-collector:v0.49.0",
		"AOT_CONFIG_CONTENT",
		"/livento/prod/shared/OTEL_COLLECTOR_CONFIG",
		"readonlyRootFilesystem",
	} {
		if !strings.Contains(ecsSidecar, required) {
			t.Errorf("ECS ADOT sidecar definition is missing %q", required)
		}
	}
	if strings.Contains(strings.ToLower(ecsSidecar), "access_key") || strings.Contains(strings.ToLower(ecsSidecar), "secret_key") {
		t.Error("ECS ADOT sidecar must use the task role and must not contain static AWS credentials")
	}
}

func TestObservabilityConfigurationReachesEveryDeploymentShape(t *testing.T) {
	repositoryRoot := filepath.Join("..", "..")
	for _, relativePath := range []string{
		".env.example",
		"docker-compose.yaml",
		filepath.Join("deployments", "free-preview", ".env.example"),
		filepath.Join("deployments", "free-preview", "compose.yaml"),
		filepath.Join("deployments", "k8s", "configmap.yaml"),
	} {
		content := readContractFile(t, filepath.Join(repositoryRoot, relativePath))
		for _, required := range []string{
			"OTEL_TRACING_ENABLED",
			"OTEL_EXPORTER_OTLP_ENDPOINT",
			"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT",
			"OTEL_EXPORTER_OTLP_PROTOCOL",
			"OTEL_TRACE_SAMPLE_RATIO",
			"OTEL_DEPLOYMENT_ENVIRONMENT",
			"OTEL_SERVICE_VERSION",
		} {
			if !strings.Contains(content, required) {
				t.Errorf("%s is missing %q", relativePath, required)
			}
		}
	}
}
