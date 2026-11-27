package contract

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestAWSProductionFoundationUsesPrivateEncryptedFailClosedDefaults(t *testing.T) {
	repositoryRoot := filepath.Join("..", "..")
	moduleRoot := filepath.Join(repositoryRoot, "infrastructure", "modules", "aws-mvp-foundation")

	network := readContractFile(t, filepath.Join(moduleRoot, "network.tf"))
	for _, required := range []string{
		"for_each = var.cloudflare_ipv4_cidrs",
		"referenced_security_group_id = aws_security_group.alb.id",
		"ECS container instances; no direct public ingress",
		"map_public_ip_on_launch = false",
		"app_service_connect",
	} {
		if !strings.Contains(network, required) {
			t.Errorf("AWS foundation network is missing %q", required)
		}
	}

	storage := readContractFile(t, filepath.Join(moduleRoot, "storage.tf"))
	for _, required := range []string{
		"enable_key_rotation     = true",
		"object_ownership = \"BucketOwnerEnforced\"",
		"restrict_public_buckets = true",
		"sse_algorithm     = \"aws:kms\"",
		"DenyInsecureTransport",
		"logdelivery.elasticloadbalancing.amazonaws.com",
		"CloudWatchAlarmNotificationEncryption",
		"SNSIncidentNotificationEncryption",
		"kms:EncryptionContext:aws:sns:topicArn",
	} {
		if !strings.Contains(storage, required) {
			t.Errorf("AWS foundation storage is missing %q", required)
		}
	}

	database := readContractFile(t, filepath.Join(moduleRoot, "database.tf"))
	for _, required := range []string{
		"manage_master_user_password   = true",
		"publicly_accessible    = false",
		"deletion_protection                 = true",
		"prevent_destroy = true",
	} {
		if !strings.Contains(database, required) {
			t.Errorf("AWS production database is missing %q", required)
		}

	}

	monitoring := readContractFile(t, filepath.Join(moduleRoot, "monitoring.tf"))
	normalizedMonitoring := strings.Join(strings.Fields(monitoring), " ")
	for _, required := range []string{
		`resource "aws_sns_topic" "incidents"`,
		`kms_master_key_id = aws_kms_key.platform.arn`,
		`identifiers = ["cloudwatch.amazonaws.com"]`,
		`variable = "aws:SourceAccount"`,
		`variable = "aws:SourceArn"`,
		`alarm_actions = [aws_sns_topic.incidents.arn]`,
		`ok_actions = [aws_sns_topic.incidents.arn]`,
		`metric_name = "MaximumUsedTransactionIDs"`,
		`resource "aws_cloudwatch_dashboard" "platform"`,
	} {
		if !strings.Contains(normalizedMonitoring, required) {
			t.Errorf("AWS production monitoring is missing %q", required)
		}
	}

}

func TestAWSOriginAndAccessLogControls(t *testing.T) {
	root := filepath.Join("..", "..", "infrastructure", "modules")
	checkBlock := func(file, address string, required ...string) {
		t.Helper()
		_, remainder, found := strings.Cut(readContractFile(t, filepath.Join(root, file)), address+" {")
		if !found {
			t.Fatalf("%s is missing %s", file, address)
		}
		body, _, found := strings.Cut(remainder, "\n}")
		if !found {
			t.Fatalf("%s has no closing brace for %s", file, address)
		}
		normalized := strings.Join(strings.Fields(body), " ")
		for _, fragment := range required {
			if !strings.Contains(normalized, fragment) {
				t.Errorf("%s is missing %q", address, fragment)
			}
		}
	}

	checkBlock("ecs-services/routing.tf", `resource "aws_lb_listener_rule" "health"`,
		`values = ["/healthz"]`, `status_code = "200"`,
		`http_header_name = "X-Livento-Origin-Verify" values = [var.cloudflare_origin_verify_token]`)
	checkBlock("aws-mvp-foundation/edge.tf", `resource "aws_lb_listener" "https"`,
		`protocol = "HTTPS"`, `ssl_policy = "ELBSecurityPolicy-TLS13-1-2-2021-06"`,
		`default_action { type = "fixed-response"`, `status_code = "404"`)
	checkBlock("aws-mvp-foundation/edge.tf", `resource "aws_lb" "api"`,
		`access_logs { bucket = aws_s3_bucket.access_logs.id prefix = "alb" enabled = true }`,
		`depends_on = [ aws_s3_bucket_policy.access_logs, aws_s3_bucket_ownership_controls.access_logs, aws_s3_bucket_server_side_encryption_configuration.access_logs, ]`)
	checkBlock("aws-mvp-foundation/storage.tf", `resource "aws_s3_bucket_server_side_encryption_configuration" "access_logs"`,
		`bucket = aws_s3_bucket.access_logs.id`, `sse_algorithm = "AES256"`)
	checkBlock("aws-mvp-foundation/storage.tf", `resource "aws_s3_bucket_server_side_encryption_configuration" "media"`,
		`bucket = aws_s3_bucket.media.id`, `sse_algorithm = "aws:kms"`)
	checkBlock("aws-mvp-foundation/storage.tf", `resource "aws_s3_bucket_public_access_block" "access_logs"`,
		`block_public_acls = true block_public_policy = true ignore_public_acls = true restrict_public_buckets = true`)
	checkBlock("aws-mvp-foundation/storage.tf", `resource "aws_s3_bucket_ownership_controls" "access_logs"`,
		`object_ownership = "BucketOwnerEnforced"`)
	checkBlock("aws-mvp-foundation/storage.tf", `resource "aws_s3_bucket_lifecycle_configuration" "access_logs"`,
		`status = "Enabled"`, `expiration { days = 90 }`)
	checkBlock("aws-mvp-foundation/storage.tf", `resource "aws_s3_bucket" "access_logs"`,
		`prevent_destroy = true`)
	checkBlock("aws-mvp-foundation/storage.tf", `data "aws_iam_policy_document" "access_logs"`,
		`actions = ["s3:PutObject"]`, `/alb/AWSLogs/`, `logdelivery.elasticloadbalancing.amazonaws.com`,
		`variable = "aws:SourceAccount"`, `variable = "aws:SourceArn"`,
		`sid = "DenyInsecureTransport" effect = "Deny"`, `variable = "aws:SecureTransport" values = ["false"]`)
}

func TestAWSAppSecurityGroupDoesNotAllowVPCWideDNS(t *testing.T) {
	network := readContractFile(t, filepath.Join("..", "..", "infrastructure", "modules", "aws-mvp-foundation", "network.tf"))
	for _, block := range strings.Split(network, `resource "aws_vpc_security_group_egress_rule" "`)[1:] {
		body, _, _ := strings.Cut(block, "\n}")
		normalized := strings.Join(strings.Fields(body), " ")
		if strings.Contains(normalized, "security_group_id = aws_security_group.app.id") &&
			(strings.Contains(normalized, "from_port = 53 ") || strings.Contains(normalized, "to_port = 53 ")) {
			t.Error("app security group must use the AWS resolver without an explicit DNS egress rule")
		}
	}
}

func TestECSProductionDeploysImmutableLeastPrivilegeProcesses(t *testing.T) {
	repositoryRoot := filepath.Join("..", "..")
	moduleRoot := filepath.Join(repositoryRoot, "infrastructure", "modules", "ecs-services")

	locals := readContractFile(t, filepath.Join(moduleRoot, "locals.tf"))
	for _, service := range []string{
		"auth-service", "tenant-service", "ai-host-service", "stream-service",
		"platform-connector-service", "ai-connector-service", "realtime-gateway",
		"usage-service", "analytics-service", "moderation-service", "audit-service",
		"customer-service", "ai-publisher-agent",
	} {
		if !strings.Contains(locals, service) {
			t.Errorf("ECS production service inventory is missing %s", service)
		}
	}
	if !strings.Contains(locals, "OTEL_EXPORTER_OTLP_ENDPOINT") || !strings.Contains(locals, "http://172.17.0.1:4318") {
		t.Error("ECS services must export to the node-local ADOT daemon")
	}

	tasks := readContractFile(t, filepath.Join(moduleRoot, "tasks.tf"))
	for _, required := range []string{
		"readonlyRootFilesystem = true",
		"cpu_architecture        = \"ARM64\"",
		"@sha256:[0-9a-f]{64}$",
		"user                   = \"65532\"",
		"repositoryCredentials",
	} {
		if !strings.Contains(tasks, required) {
			t.Errorf("ECS task definitions are missing %q", required)
		}
	}
	if !strings.Contains(strings.Join(strings.Fields(tasks), " "), "memory = each.value.memory * 2") {
		t.Error("ECS application containers must have a hard memory limit above their reservation")
	}

	routing := readContractFile(t, filepath.Join(moduleRoot, "routing.tf"))
	normalizedRouting := strings.Join(strings.Fields(routing), " ")
	if !strings.Contains(normalizedRouting, "type = \"url-rewrite\"") || !strings.Contains(normalizedRouting, "regex_values") {
		t.Error("ALB routing must preserve the Nginx prefix-stripping contract with URL rewrites")
	}
	for _, required := range []string{
		`http_header_name = "X-Livento-Origin-Verify"`,
		`values = [var.cloudflare_origin_verify_token]`,
	} {
		if !strings.Contains(normalizedRouting, required) {
			t.Errorf("ALB application routes must require the Cloudflare origin verification header; missing %q", required)
		}
	}
	if !strings.Contains(locals, "tiktok|facebook|instagram|youtube|twitch|shopee|lazada|zalo|x|linkedin|kick|custom") {
		t.Error("ALB must route every catalog webhook endpoint to the fail-closed platform handler")
	}

	monitoring := readContractFile(t, filepath.Join(moduleRoot, "monitoring.tf"))
	normalizedMonitoring := strings.Join(strings.Fields(monitoring), " ")
	for _, required := range []string{
		`metric_name = "RunningTaskCount"`,
		`namespace = "ECS/ContainerInsights"`,
		`treat_missing_data = "breaching"`,
		`alarm_actions = local.alarm_actions`,
		`resource "aws_cloudwatch_dashboard" "services"`,
	} {
		if !strings.Contains(normalizedMonitoring, required) {
			t.Errorf("ECS service monitoring is missing %q", required)
		}
	}

	recording := readContractFile(t, filepath.Join(moduleRoot, "recording.tf"))
	normalizedRecording := strings.Join(strings.Fields(recording), " ")
	for _, required := range []string{
		`count = var.enable_livekit_recording_role ? 1 : 0`,
		`variable = "sts:ExternalId"`,
		`identifiers = [var.livekit_egress_principal_arn]`,
		`resources = ["${var.media_bucket_arn}/recordings/*"]`,
		`"s3:PutObject"`,
		`variable = "kms:EncryptionContext:aws:s3:arn"`,
		`prevent_destroy = true`,
	} {
		if !strings.Contains(normalizedRecording, required) {
			t.Errorf("managed LiveKit recording role is missing %q", required)
		}
	}
	if strings.Contains(recording, "iam_user") || strings.Contains(recording, "aws_iam_access_key") {
		t.Error("managed LiveKit recording must never provision a long-lived IAM user access key")
	}
}

func TestSecureDataNodeNeverFallsBackToPlaintext(t *testing.T) {
	repositoryRoot := filepath.Join("..", "..")
	moduleRoot := filepath.Join(repositoryRoot, "infrastructure", "modules", "secure-data-node")
	bootstrap := readContractFile(t, filepath.Join(moduleRoot, "templates", "secure-data-node.sh"))

	for _, required := range []string{
		"tls-port 6379",
		"port 0",
		"KAFKA_LISTENERS=SASL_SSL://:9094",
		"KAFKA_AUTO_CREATE_TOPICS_ENABLE=false",
		"<tcp_port_secure>9440</tcp_port_secure>",
		"--security-opt no-new-privileges:true",
	} {
		if !strings.Contains(bootstrap, required) {
			t.Errorf("secure data-node bootstrap is missing %q", required)
		}
	}
	if strings.Contains(bootstrap, "SASL_PLAINTEXT") {
		t.Error("production Kafka must not expose SASL over plaintext")
	}

	compute := readContractFile(t, filepath.Join(moduleRoot, "compute.tf"))
	for _, required := range []string{
		"http_tokens                 = \"required\"",
		"associate_public_ip_address = true",
		"prevent_destroy = true",
		"@sha256:[0-9a-f]{64}$",
	} {
		if !strings.Contains(compute, required) {
			t.Errorf("secure data-node compute is missing %q", required)
		}
	}

	rootVariables := readContractFile(t, filepath.Join(repositoryRoot, "infrastructure", "environments", "production", "variables.tf"))
	for _, disabledByDefault := range []string{"variable \"enable_data_node\"", "variable \"deploy_services\""} {
		position := strings.Index(rootVariables, disabledByDefault)
		if position < 0 {
			t.Errorf("%s must be present and disabled until readiness gates pass", disabledByDefault)
			continue
		}

		variableBlock := rootVariables[position:]
		if nextVariable := strings.Index(variableBlock[len(disabledByDefault):], "\nvariable \""); nextVariable >= 0 {
			variableBlock = variableBlock[:len(disabledByDefault)+nextVariable]
		}
		if !strings.Contains(variableBlock, "default = false") && !strings.Contains(variableBlock, "default     = false") {
			t.Errorf("%s must be present and disabled until readiness gates pass", disabledByDefault)
		}
	}
}

func TestProductionDataPlaneSmokeIsDryRunFirstAndCredentialSafe(t *testing.T) {
	repositoryRoot := filepath.Join("..", "..")
	script := readContractFile(t, filepath.Join(repositoryRoot, "scripts", "production", "Test-LiventoDataPlane.ps1"))
	normalized := strings.Join(strings.Fields(script), " ")

	for _, required := range []string{
		`if (-not $Apply)`,
		`AWS-RunShellScript`,
		`Refusing to run an SSM smoke test with the AWS root identity`,
		`shred -u`,
		`-verify_hostname "$DATA_HOST"`,
		`<verificationMode>strict</verificationMode>`,
		`KAFKA_AUTO_CREATE_TOPICS_ENABLE=false`,
		`retention.ms=3600000`,
		`Redis authenticated roundtrip succeeded`,
		`ClickHouse authenticated TLS query succeeded`,
	} {
		if !strings.Contains(normalized, required) {
			t.Errorf("production data-plane smoke automation is missing %q", required)
		}
	}
	if strings.Contains(script, "set -x") {
		t.Error("production data-plane smoke automation must never enable shell tracing around credentials")
	}

	bootstrap := readContractFile(t, filepath.Join(repositoryRoot, "infrastructure", "modules", "secure-data-node", "templates", "secure-data-node.sh"))
	if !strings.Contains(bootstrap, "livento.platform.smoke") || !strings.Contains(bootstrap, "KAFKA_AUTO_CREATE_TOPICS_ENABLE=false") {
		t.Error("the short-retention smoke topic must be explicitly provisioned while Kafka auto-create remains disabled")
	}

	workflow := readContractFile(t, filepath.Join(repositoryRoot, ".github", "workflows", "ci.yml"))
	if !strings.Contains(workflow, "Validate production data-plane smoke automation") || !strings.Contains(workflow, "Test-LiventoDataPlane.ps1 | bash -n") {
		t.Error("CI must parse both the PowerShell wrapper and embedded Bash smoke payload")
	}
}

func TestProductionImagesAndS3CredentialsMinimizeRuntimeExposure(t *testing.T) {
	repositoryRoot := filepath.Join("..", "..")
	dockerfile := readContractFile(t, filepath.Join(repositoryRoot, "Dockerfile"))
	if !strings.Contains(dockerfile, "if [ \"${SERVICE_NAME}\" = \"ai-publisher-agent\" ]") {
		t.Error("FFmpeg must only be installed in ai-publisher-agent")
	}
	if strings.Contains(dockerfile, "curl \\\n    ffmpeg") {
		t.Error("FFmpeg must not be installed in every Go service image")
	}

	storage := readContractFile(t, filepath.Join(repositoryRoot, "pkg", "storage", "s3.go"))
	if !strings.Contains(storage, "if cfg.AccessKeyID != \"\"") || !strings.Contains(storage, "config.LoadDefaultConfig") {
		t.Error("S3 client must use the AWS default credential chain when static local credentials are absent")
	}

	streamMain := readContractFile(t, filepath.Join(repositoryRoot, "cmd", "stream-service", "main.go"))
	for _, required := range []string{
		"LIVEKIT_RECORDING_REQUIRED",
		"LIVEKIT_RECORDING_ASSUME_ROLE_ARN",
		"LIVEKIT_RECORDING_ASSUME_ROLE_EXTERNAL_ID",
		"static S3 credentials and recording AssumeRole cannot be configured together",
	} {
		if !strings.Contains(streamMain, required) {
			t.Errorf("stream-service managed recording configuration is missing %q", required)
		}
	}
}

func TestProductionDataClientsTrustOnlyThePrivateTLSEndpoint(t *testing.T) {
	repositoryRoot := filepath.Join("..", "..")
	productionRoot := readContractFile(t, filepath.Join(repositoryRoot, "infrastructure", "environments", "production", "main.tf"))
	for _, required := range []string{
		`truststore.pki.rds.amazonaws.com/${var.aws_region}/${var.aws_region}-bundle.pem`,
		`tier        = "Advanced"`,
		`DATABASE_TLS_CA_PEM`,
		`DATABASE_TLS_REQUIRED           = "true"`,
		`REDIS_TLS_CA_PEM`,
		`REDIS_TLS_REQUIRED              = "true"`,
		`REDIS_TLS_SERVER_NAME           = "data.livento.internal"`,
		`KAFKA_TLS_CA_PEM`,
		`KAFKA_TLS_SERVER_NAME           = "data.livento.internal"`,
		`CLICKHOUSE_TLS_CA_PEM`,
		`CLICKHOUSE_TLS_REQUIRED    = "true"`,
		`CLICKHOUSE_TLS_SERVER_NAME = "data.livento.internal"`,
	} {
		if !strings.Contains(productionRoot, required) {
			t.Errorf("production data-plane client configuration is missing %q", required)
		}
	}
	rootVariables := readContractFile(t, filepath.Join(repositoryRoot, "infrastructure", "environments", "production", "variables.tf"))
	normalizedRootVariables := strings.Join(strings.Fields(rootVariables), " ")
	if !strings.Contains(rootVariables, "TF_VAR_cloudflare_origin_verify_token") || !strings.Contains(normalizedRootVariables, "sensitive = true") {
		t.Error("Cloudflare origin verification token must be supplied as a protected sensitive Terraform variable")
	}
	normalizedProductionRoot := strings.Join(strings.Fields(productionRoot), " ")
	if !strings.Contains(normalizedProductionRoot, `cloudflare_origin_verify_token = var.cloudflare_origin_verify_token`) {
		t.Error("production services must receive the Cloudflare origin verification token")
	}
	for _, required := range []string{`BUDGET_POLICY_ENABLED = "true"`, `BUDGET_FAIL_OPEN = "false"`} {
		if !strings.Contains(normalizedProductionRoot, required) {
			t.Errorf("production policy configuration is missing %q", required)
		}
	}

	redisClient := readContractFile(t, filepath.Join(repositoryRoot, "pkg", "database", "redis.go"))
	if !strings.Contains(redisClient, "tls.VersionTLS12") || !strings.Contains(redisClient, "AppendCertsFromPEM") {
		t.Error("Redis client must enforce TLS 1.2+ and trust the injected private CA")
	}

	analyticsClient := readContractFile(t, filepath.Join(repositoryRoot, "cmd", "analytics-service", "main.go"))
	if !strings.Contains(analyticsClient, "tls.VersionTLS12") || !strings.Contains(analyticsClient, "AppendCertsFromPEM") || !strings.Contains(analyticsClient, "skip_verify is not allowed") {
		t.Error("ClickHouse client must enforce verified TLS 1.2+ and trust the injected private CA")
	}

	postgresClient := readContractFile(t, filepath.Join(repositoryRoot, "pkg", "database", "postgres.go"))
	if !strings.Contains(postgresClient, "tls.VersionTLS12") || !strings.Contains(postgresClient, "AppendCertsFromPEM") || !strings.Contains(postgresClient, "sslmode=verify-full") {
		t.Error("PostgreSQL client must require verify-full TLS 1.2+ and trust the official RDS CA bundle")
	}
}

func TestProductionServicesReceiveOnlyTheirRequiredDataPlaneSecrets(t *testing.T) {
	repositoryRoot := filepath.Join("..", "..")
	productionRoot := readContractFile(t, filepath.Join(repositoryRoot, "infrastructure", "environments", "production", "main.tf"))
	normalized := strings.Join(strings.Fields(productionRoot), " ")

	for _, required := range []string{
		"http_security_parameters = {",
		"database_parameters = {",
		"redis_parameters = {",
		"kafka_parameters = {",
		"auth-service = merge(local.http_security_parameters, local.database_parameters, local.redis_parameters)",
		"audit-service = merge(local.http_security_parameters, {",
		"analytics-service = merge(local.http_security_parameters, local.kafka_parameters, {",
		"ai-publisher-agent = merge(local.kafka_parameters, {",
	} {
		if !strings.Contains(normalized, required) {
			t.Errorf("production per-service secret mapping is missing %q", required)
		}
	}

	if strings.Contains(productionRoot, "shared_http_parameters") {
		t.Error("production must not grant every HTTP service the full database, Redis and Kafka secret set")
	}
}
