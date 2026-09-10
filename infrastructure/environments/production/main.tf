provider "aws" {
  region = var.aws_region

  default_tags {
    tags = merge(var.tags, {
      Environment = var.deployment_environment
      ManagedBy   = "terraform"
      Project     = var.project_name
    })
  }
}

data "aws_caller_identity" "current" {}
data "aws_partition" "current" {}
data "aws_region" "current" {}
data "aws_availability_zones" "available" {
  state = "available"
}

data "http" "cloudflare_ipv4" {
  count = var.cloudflare_ipv4_cidrs == null ? 1 : 0
  url   = "https://www.cloudflare.com/ips-v4"

  request_headers = { Accept = "text/plain" }
}

data "http" "cloudflare_ipv6" {
  count = var.cloudflare_ipv6_cidrs == null ? 1 : 0
  url   = "https://www.cloudflare.com/ips-v6"

  request_headers = { Accept = "text/plain" }
}

data "http" "rds_ca_bundle" {
  url = "https://truststore.pki.rds.amazonaws.com/${var.aws_region}/${var.aws_region}-bundle.pem"

  request_headers = { Accept = "application/x-pem-file,text/plain" }
}

resource "aws_ssm_parameter" "rds_ca_bundle" {
  name        = "${local.ssm_prefix}/shared/DATABASE_TLS_CA_PEM"
  description = "Public AWS RDS regional root CA bundle used for verify-full PostgreSQL connections."
  type        = "String"
  tier        = "Advanced"
  value       = trimspace(data.http.rds_ca_bundle.response_body)

  lifecycle {
    precondition {
      condition = (
        strcontains(data.http.rds_ca_bundle.response_body, "-----BEGIN CERTIFICATE-----") &&
        length(data.http.rds_ca_bundle.response_body) <= 8192
      )
      error_message = "The official regional RDS CA bundle must be valid PEM and fit the SSM Advanced 8 KiB limit."
    }
  }
}

locals {
  availability_zones      = length(var.availability_zones) == 2 ? var.availability_zones : slice(data.aws_availability_zones.available.names, 0, 2)
  ssm_environment_segment = var.deployment_environment == "production" ? "prod" : var.deployment_environment
  ssm_prefix              = "/${var.project_name}/${local.ssm_environment_segment}"

  cloudflare_ipv4_cidrs = var.cloudflare_ipv4_cidrs == null ? toset(compact(split("\n", trimspace(data.http.cloudflare_ipv4[0].response_body)))) : var.cloudflare_ipv4_cidrs
  cloudflare_ipv6_cidrs = var.cloudflare_ipv6_cidrs == null ? toset(compact(split("\n", trimspace(data.http.cloudflare_ipv6[0].response_body)))) : var.cloudflare_ipv6_cidrs

  http_security_parameters = {
    JWT_SECRET           = "${local.ssm_prefix}/shared/JWT_SECRET"
    CSRF_KEY             = "${local.ssm_prefix}/shared/CSRF_KEY"
    METRICS_BEARER_TOKEN = "${local.ssm_prefix}/shared/METRICS_BEARER_TOKEN"
  }

  database_parameters = {
    DATABASE_URL        = "${local.ssm_prefix}/shared/DATABASE_URL"
    DATABASE_TLS_CA_PEM = aws_ssm_parameter.rds_ca_bundle.name
  }

  redis_parameters = {
    REDIS_URL        = "${local.ssm_prefix}/shared/REDIS_URL"
    REDIS_TLS_CA_PEM = "${local.ssm_prefix}/data-node/TLS_CA_PEM"
  }

  kafka_parameters = {
    KAFKA_BROKERS       = "${local.ssm_prefix}/shared/KAFKA_BROKERS"
    KAFKA_SASL_USERNAME = "${local.ssm_prefix}/data-node/KAFKA_SASL_USERNAME"
    KAFKA_SASL_PASSWORD = "${local.ssm_prefix}/data-node/KAFKA_SASL_PASSWORD"
    KAFKA_TLS_CA_PEM    = "${local.ssm_prefix}/data-node/TLS_CA_PEM"
  }

  core_service_parameter_names = {
    auth-service    = merge(local.http_security_parameters, local.database_parameters, local.redis_parameters)
    tenant-service  = merge(local.http_security_parameters, local.database_parameters)
    ai-host-service = merge(local.http_security_parameters, local.database_parameters)
    analytics-service = merge(local.http_security_parameters, local.kafka_parameters, {
      CLICKHOUSE_DSN        = "${local.ssm_prefix}/shared/CLICKHOUSE_DSN"
      CLICKHOUSE_TLS_CA_PEM = "${local.ssm_prefix}/data-node/TLS_CA_PEM"
    })
    moderation-service = merge(local.http_security_parameters, local.database_parameters, local.kafka_parameters)
    audit-service = merge(local.http_security_parameters, {
      AUDIT_LOG_HMAC_SECRET = "${local.ssm_prefix}/audit-service/AUDIT_LOG_HMAC_SECRET"
    })
    customer-service = merge(local.http_security_parameters, local.database_parameters, {
      CUSTOMER_INTERNAL_SECRET = "${local.ssm_prefix}/customer-service/CUSTOMER_INTERNAL_SECRET"
    })
    realtime-gateway = merge(local.http_security_parameters, local.database_parameters, local.kafka_parameters, {
      REALTIME_INTERNAL_SECRET = "${local.ssm_prefix}/realtime-gateway/REALTIME_INTERNAL_SECRET"
    })
    usage-service = merge(local.http_security_parameters, local.database_parameters, local.kafka_parameters, {
      BUDGET_INTERNAL_SECRET = "${local.ssm_prefix}/usage-service/BUDGET_INTERNAL_SECRET"
    })
    stream-service = merge(local.http_security_parameters, local.database_parameters, local.kafka_parameters, {
      AI_CONNECTOR_INTERNAL_SECRET       = "${local.ssm_prefix}/stream-service/AI_CONNECTOR_INTERNAL_SECRET"
      LIVEKIT_API_KEY                    = "${local.ssm_prefix}/stream-service/LIVEKIT_API_KEY"
      LIVEKIT_API_SECRET                 = "${local.ssm_prefix}/stream-service/LIVEKIT_API_SECRET"
      PLATFORM_CONNECTOR_INTERNAL_SECRET = "${local.ssm_prefix}/stream-service/PLATFORM_CONNECTOR_INTERNAL_SECRET"
      STREAM_AI_WEBHOOK_SECRET           = "${local.ssm_prefix}/stream-service/STREAM_AI_WEBHOOK_SECRET"
      STUDIO_LAYOUT_SIGNING_SECRET       = "${local.ssm_prefix}/stream-service/STUDIO_LAYOUT_SIGNING_SECRET"
    })
    ai-connector-service = merge(local.http_security_parameters, local.database_parameters, local.kafka_parameters, {
      AI_RUNTIME_ADMIN_TOKEN        = "${local.ssm_prefix}/ai-connector-service/AI_RUNTIME_ADMIN_TOKEN"
      AI_RUNTIME_MEDIA_SECRET       = "${local.ssm_prefix}/ai-connector-service/AI_RUNTIME_MEDIA_SECRET"
      AI_RUNTIME_OPERATOR_SECRET    = "${local.ssm_prefix}/ai-connector-service/AI_RUNTIME_OPERATOR_SECRET"
      AI_RUNTIME_VIEWER_TOKEN       = "${local.ssm_prefix}/ai-connector-service/AI_RUNTIME_VIEWER_TOKEN"
      BUDGET_INTERNAL_SECRET        = "${local.ssm_prefix}/ai-connector-service/BUDGET_INTERNAL_SECRET"
      STREAM_SERVICE_WEBHOOK_SECRET = "${local.ssm_prefix}/ai-connector-service/STREAM_SERVICE_WEBHOOK_SECRET"
    })
    platform-connector-service = merge(local.http_security_parameters, local.database_parameters, local.redis_parameters, local.kafka_parameters, {
      FACEBOOK_WEBHOOK_VERIFY_TOKEN      = "${local.ssm_prefix}/platform-connector-service/FACEBOOK_WEBHOOK_VERIFY_TOKEN"
      PLATFORM_CONNECTOR_INTERNAL_SECRET = "${local.ssm_prefix}/platform-connector-service/PLATFORM_CONNECTOR_INTERNAL_SECRET"
      PLATFORM_OAUTH_STATE_SECRET        = "${local.ssm_prefix}/platform-connector-service/PLATFORM_OAUTH_STATE_SECRET"
      PLATFORM_TOKEN_ENCRYPTION_KEY      = "${local.ssm_prefix}/platform-connector-service/PLATFORM_TOKEN_ENCRYPTION_KEY"
      TIKTOK_CLIENT_KEY                  = "${local.ssm_prefix}/platform-connector-service/TIKTOK_CLIENT_KEY"
      TIKTOK_CLIENT_SECRET               = "${local.ssm_prefix}/platform-connector-service/TIKTOK_CLIENT_SECRET"
      TIKTOK_OAUTH_STATE_SECRET          = "${local.ssm_prefix}/platform-connector-service/TIKTOK_OAUTH_STATE_SECRET"
      TWITCH_EVENTSUB_SECRET             = "${local.ssm_prefix}/platform-connector-service/TWITCH_EVENTSUB_SECRET"
      YOUTUBE_WEBHOOK_VERIFY_TOKEN       = "${local.ssm_prefix}/platform-connector-service/YOUTUBE_WEBHOOK_VERIFY_TOKEN"
      YOUTUBE_WEBHOOK_SECRET             = "${local.ssm_prefix}/platform-connector-service/YOUTUBE_WEBHOOK_SECRET"
    })
    ai-publisher-agent = merge(local.kafka_parameters, {
      LIVEKIT_API_KEY    = "${local.ssm_prefix}/stream-service/LIVEKIT_API_KEY"
      LIVEKIT_API_SECRET = "${local.ssm_prefix}/stream-service/LIVEKIT_API_SECRET"
    })
  }

  merged_service_parameter_names = {
    for service, parameters in local.core_service_parameter_names : service => merge(
      parameters,
      lookup(var.additional_service_parameter_names, service, {}),
    )
  }

  service_secret_parameter_arns = {
    for service, parameters in local.merged_service_parameter_names : service => {
      for environment_name, parameter_name in parameters : environment_name => "arn:${data.aws_partition.current.partition}:ssm:${data.aws_region.current.region}:${data.aws_caller_identity.current.account_id}:parameter/${trimprefix(parameter_name, "/")}"
    }
  }

  shared_environment = merge({
    PUBLIC_BASE_URL                 = var.public_api_url
    PUBLIC_API_URL                  = var.public_api_url
    PUBLIC_WEB_URL                  = var.public_web_url
    ALLOWED_ORIGINS                 = join(",", sort(tolist(var.frontend_origins)))
    S3_REGION                       = var.aws_region
    S3_BUCKET                       = module.foundation.media_bucket_name
    LIVEKIT_HOST                    = var.livekit_url
    KAFKA_SECURITY_PROTOCOL         = "SASL_SSL"
    KAFKA_SASL_MECHANISM            = "PLAIN"
    KAFKA_TLS_SERVER_NAME           = "data.livento.internal"
    KAFKA_ALLOW_AUTO_TOPIC_CREATION = "false"
    REDIS_TLS_REQUIRED              = "true"
    REDIS_TLS_SERVER_NAME           = "data.livento.internal"
    DATABASE_TLS_REQUIRED           = "true"
  }, var.shared_environment)

  service_environment = merge({
    stream-service = {
      AI_CONNECTOR_INTERNAL_URL             = "http://ai-connector-service:8006"
      PLATFORM_CONNECTOR_INTERNAL_URL       = "http://platform-connector-service:8005"
      LIVEKIT_DIRECT_OUTPUT_SECRETS_ENABLED = "false"
      STUDIO_EGRESS_LAYOUT_URL              = var.studio_layout_url
      STREAM_EVENT_PUBLISHING_ENABLED       = "true"
      CHAT_SIMULATOR_ENABLED                = "false"
    }
    ai-connector-service = {
      STREAM_SERVICE_URL           = "http://stream-service:8004"
      USAGE_SERVICE_URL            = "http://usage-service:8008"
      AI_RUNTIME_BASE_URL          = var.ai_runtime_base_url
      AI_RUNTIME_OPERATOR_USER_IDS = join(",", sort(tolist(var.ai_runtime_operator_user_ids)))
      AI_RUNTIME_SESSION_SANDBOX   = "false"
      BUDGET_POLICY_ENABLED        = "true"
      BUDGET_FAIL_OPEN             = "false"
    }
    platform-connector-service = {
      BROADCAST_RTMP_ALLOWED_HOST_SUFFIXES    = join(",", sort(tolist(var.broadcast_rtmp_allowed_host_suffixes)))
      COMMENT_DISPATCHER_ENABLED              = "true"
      COMMENT_RELAY_DEFAULT_TTL               = "4h"
      COMMENT_RELAY_MIN_TTL                   = "15m"
      COMMENT_RELAY_MAX_TTL                   = "12h"
      COMMENT_RELAY_MAX_ACTIVE_GRANTS         = "3"
      COMMENT_RELAY_RATE_LIMIT_PER_SECOND     = "25"
      COMMENT_RELAY_RATE_LIMIT_PER_MINUTE     = "600"
      PLATFORM_EVENT_SIMULATOR_ENABLED        = "false"
      PLATFORM_OAUTH_ALLOWED_REDIRECT_ORIGINS = join(",", sort(tolist(var.frontend_origins)))
      PLATFORM_TOKEN_ENCRYPTION_KEY_ID        = "v1"
      TIKTOK_REDIRECT_URI                     = "${trimsuffix(var.public_web_url, "/")}/tiktok/oauth/callback"
      TIKTOK_SCOPES                           = "user.info.basic"
      FACEBOOK_COMMENT_COLLECTOR_ENABLED      = "false"
      FACEBOOK_COMMENT_APP_REVIEW_APPROVED    = "false"
      TWITCH_EVENTSUB_MANAGER_ENABLED         = "false"
      TWITCH_EVENTSUB_CALLBACK_URL            = "${trimsuffix(var.public_api_url, "/")}/api/v1/webhook/twitch"
      YOUTUBE_COMMENT_COLLECTOR_ENABLED       = "true"
    }
    realtime-gateway = {
      REALTIME_KAFKA_ENABLED = "true"
    }
    usage-service = {
      USAGE_KAFKA_ENABLED = "true"
    }
    analytics-service = {
      CLICKHOUSE_TLS_REQUIRED    = "true"
      CLICKHOUSE_TLS_SERVER_NAME = "data.livento.internal"
    }
    moderation-service = {
      MODERATION_CHAT_GATE_ENABLED = "true"
    }
    customer-service = {
      SUPPORT_NOTIFICATION_EMAIL = "livento495@gmail.com"
    }
  }, var.service_environment)
}

module "foundation" {
  source = "../../modules/aws-mvp-foundation"

  project_name                         = var.project_name
  environment                          = var.deployment_environment
  availability_zones                   = local.availability_zones
  vpc_cidr                             = var.vpc_cidr
  public_subnet_cidrs                  = var.public_subnet_cidrs
  database_subnet_cidrs                = var.database_subnet_cidrs
  cloudflare_ipv4_cidrs                = local.cloudflare_ipv4_cidrs
  cloudflare_ipv6_cidrs                = local.cloudflare_ipv6_cidrs
  certificate_arn                      = var.certificate_arn
  frontend_origins                     = var.frontend_origins
  app_instance_types                   = var.app_instance_types
  app_capacity                         = var.app_capacity
  database_instance_class              = var.database_instance_class
  database_engine_version              = var.database_engine_version
  database_ca_cert_identifier          = var.database_ca_cert_identifier
  database_multi_az                    = var.database_multi_az
  database_final_snapshot_identifier   = var.database_final_snapshot_identifier
  log_retention_days                   = var.log_retention_days
  monthly_budget_usd                   = var.monthly_budget_usd
  budget_alert_email                   = var.budget_alert_email
  incident_alert_email                 = var.incident_alert_email
  database_connection_alarm_threshold  = var.database_connection_alarm_threshold
  database_freeable_memory_alarm_bytes = var.database_freeable_memory_alarm_bytes
  permissions_boundary_arn             = var.permissions_boundary_arn
  tags                                 = var.tags
}

module "data_node" {
  count  = var.enable_data_node ? 1 : 0
  source = "../../modules/secure-data-node"

  project_name             = var.project_name
  environment              = var.deployment_environment
  aws_region               = var.aws_region
  vpc_id                   = module.foundation.vpc_id
  vpc_cidr                 = var.vpc_cidr
  subnet_id                = module.foundation.public_subnet_ids[0]
  app_security_group_id    = module.foundation.app_security_group_id
  kms_key_arn              = module.foundation.platform_kms_key_arn
  instance_type            = var.data_node_instance_type
  data_volume_size_gib     = var.data_node_volume_size_gib
  backup_retention_days    = var.data_node_backup_retention_days
  log_retention_days       = var.log_retention_days
  permissions_boundary_arn = var.permissions_boundary_arn
  parameter_names = {
    clickhouse_password     = "${local.ssm_prefix}/data-node/CLICKHOUSE_PASSWORD"
    clickhouse_user         = "${local.ssm_prefix}/data-node/CLICKHOUSE_USER"
    kafka_cluster_id        = "${local.ssm_prefix}/data-node/KAFKA_CLUSTER_ID"
    kafka_keystore_password = "${local.ssm_prefix}/data-node/KAFKA_KEYSTORE_PASSWORD"
    kafka_sasl_password     = "${local.ssm_prefix}/data-node/KAFKA_SASL_PASSWORD"
    kafka_sasl_username     = "${local.ssm_prefix}/data-node/KAFKA_SASL_USERNAME"
    redis_password          = "${local.ssm_prefix}/data-node/REDIS_PASSWORD"
    tls_ca_pem              = "${local.ssm_prefix}/data-node/TLS_CA_PEM"
    tls_cert_pem            = "${local.ssm_prefix}/data-node/TLS_CERT_PEM"
    tls_key_pem             = "${local.ssm_prefix}/data-node/TLS_KEY_PEM"
  }
  parameter_prefix = "${local.ssm_prefix}/data-node"
  tags             = var.tags
}

module "services" {
  source = "../../modules/ecs-services"

  deploy_services                 = var.deploy_services
  project_name                    = var.project_name
  environment                     = var.deployment_environment
  aws_region                      = var.aws_region
  vpc_id                          = module.foundation.vpc_id
  cluster_arn                     = module.foundation.cluster_arn
  cluster_name                    = module.foundation.cluster_name
  capacity_provider_name          = module.foundation.capacity_provider_name
  https_listener_arn              = module.foundation.https_listener_arn
  cloudflare_origin_verify_token  = var.cloudflare_origin_verify_token
  image_refs                      = var.image_refs
  registry_credentials_secret_arn = var.registry_credentials_secret_arn
  shared_environment              = local.shared_environment
  service_environment             = local.service_environment
  service_secret_parameter_arns   = local.service_secret_parameter_arns
  otel_config_parameter_arn       = "arn:${data.aws_partition.current.partition}:ssm:${data.aws_region.current.region}:${data.aws_caller_identity.current.account_id}:parameter/${trimprefix(local.ssm_prefix, "/")}/shared/OTEL_COLLECTOR_CONFIG"
  kms_key_arn                     = module.foundation.platform_kms_key_arn
  media_bucket_arn                = module.foundation.media_bucket_arn
  enable_livekit_recording_role   = var.enable_livekit_recording_role
  livekit_egress_principal_arn    = var.livekit_egress_principal_arn
  livekit_egress_external_id      = var.livekit_egress_external_id
  app_security_group_id           = module.foundation.app_security_group_id
  alarm_topic_arn                 = module.foundation.incident_topic_arn
  log_retention_days              = var.log_retention_days
  permissions_boundary_arn        = var.permissions_boundary_arn
  tags                            = var.tags
}

check "service_release_inputs" {
  assert {
    condition     = !var.deploy_services || length(var.image_refs) == 13
    error_message = "Set all 13 immutable image_refs before deploy_services=true."
  }

  assert {
    condition     = !var.deploy_services || var.enable_data_node || var.external_data_plane_acknowledged
    error_message = "Before deploy_services=true, enable the secure data node or explicitly acknowledge a separately secured external data plane."
  }

  assert {
    condition     = !var.deploy_services || can(regex("^[A-Za-z0-9_-]{43,128}$", var.cloudflare_origin_verify_token))
    error_message = "Before deploy_services=true, configure a base64url Cloudflare origin verification token through a protected TF_VAR secret."
  }

  assert {
    condition = !var.deploy_services || (
      var.enable_livekit_recording_role &&
      var.livekit_egress_principal_arn != "" &&
      length(var.livekit_egress_external_id) >= 16
    )
    error_message = "Before deploy_services=true, obtain LiveKit's AWS principal/external ID and enable the managed recording AssumeRole feature."
  }
}

check "deployment_environment_boundaries" {
  assert {
    condition = var.deployment_environment != "production" || (
      trimsuffix(var.public_api_url, "/") == "https://api.livento.me" &&
      trimsuffix(var.public_web_url, "/") == "https://livento.me" &&
      setequals(
        toset([for origin in var.frontend_origins : trimsuffix(origin, "/")]),
        toset(["https://livento.me", "https://www.livento.me"]),
      )
    )
    error_message = "Production must use the canonical api.livento.me and livento.me public boundaries."
  }

  assert {
    condition = var.deployment_environment != "staging" || (
      trimsuffix(var.public_api_url, "/") != "https://api.livento.me" &&
      trimsuffix(var.public_web_url, "/") != "https://livento.me" &&
      alltrue([
        for origin in var.frontend_origins :
        !contains(["https://livento.me", "https://www.livento.me"], trimsuffix(origin, "/"))
      ])
    )
    error_message = "Staging must not reuse a production API, web URL or browser origin."
  }

  assert {
    condition     = startswith(var.studio_layout_url, "${trimsuffix(var.public_web_url, "/")}/")
    error_message = "studio_layout_url must be served from the selected public_web_url boundary."
  }
}
