locals {
  expected_services = toset([
    "ai-connector-service",
    "ai-host-service",
    "ai-publisher-agent",
    "analytics-service",
    "audit-service",
    "auth-service",
    "customer-service",
    "moderation-service",
    "platform-connector-service",
    "realtime-gateway",
    "stream-service",
    "tenant-service",
    "usage-service",
  ])

  service_definitions = {
    auth-service               = { port = 8001, cpu = 64, memory = 256, connect = false, max_count = 3 }
    tenant-service             = { port = 8002, cpu = 64, memory = 256, connect = false, max_count = 3 }
    ai-host-service            = { port = 8003, cpu = 64, memory = 256, connect = false, max_count = 3 }
    stream-service             = { port = 8004, cpu = 128, memory = 384, connect = true, max_count = 4 }
    platform-connector-service = { port = 8005, cpu = 128, memory = 384, connect = true, max_count = 4 }
    ai-connector-service       = { port = 8006, cpu = 128, memory = 512, connect = true, max_count = 4 }
    realtime-gateway           = { port = 8007, cpu = 128, memory = 384, connect = false, max_count = 5 }
    usage-service              = { port = 8008, cpu = 64, memory = 256, connect = true, max_count = 3 }
    analytics-service          = { port = 8009, cpu = 128, memory = 384, connect = false, max_count = 3 }
    moderation-service         = { port = 8010, cpu = 64, memory = 256, connect = false, max_count = 3 }
    audit-service              = { port = 8011, cpu = 64, memory = 256, connect = false, max_count = 3 }
    customer-service           = { port = 8012, cpu = 64, memory = 256, connect = false, max_count = 3 }
  }

  agent_definitions = {
    ai-publisher-agent = { cpu = 128, memory = 512, max_count = 2 }
  }

  all_definitions = merge(local.service_definitions, local.agent_definitions)

  routes = {
    auth = {
      service       = "auth-service", priority = 100,
      regex_values  = ["^/api/v1/auth(?:/.*)?$"],
      rewrite_regex = "^/api/v1/auth(?:/(.*))?/?$", rewrite_replace = "/$1"
    }
    tenant = {
      service       = "tenant-service", priority = 110,
      regex_values  = ["^/api/v1/tenants(?:/.*)?$"],
      rewrite_regex = "^/api/v1/tenants(?:/(.*))?/?$", rewrite_replace = "/$1"
    }
    ai_hosts = {
      service       = "ai-host-service", priority = 120,
      regex_values  = ["^/api/v1/ai-hosts(?:/.*)?$"],
      rewrite_regex = "^/api/v1/ai-hosts(?:/(.*))?/?$", rewrite_replace = "/$1"
    }
    workspace_ai_hosts = {
      service       = "ai-host-service", priority = 121,
      regex_values  = ["^/api/v1/workspaces/[^/]+/ai-hosts(?:/.*)?$"],
      rewrite_regex = null, rewrite_replace = null
    }
    sessions = {
      service       = "stream-service", priority = 130,
      regex_values  = ["^/api/v1/sessions(?:/.*)?$"],
      rewrite_regex = "^/api/v1/sessions(?:/(.*))?/?$", rewrite_replace = "/$1"
    }
    studio_layout = {
      service       = "stream-service", priority = 131,
      regex_values  = ["^/api/v1/studio-layout(?:/.*)?$"],
      rewrite_regex = null, rewrite_replace = null
    }
    comment_relay = {
      service = "platform-connector-service", priority = 129,
      regex_values = [
        "^/api/v1/comment-relay(?:/.*)?$",
        "^/api/v1/workspaces/[^/]+/streams/[^/]+/comment-relay(?:/.*)?$",
      ],
      rewrite_regex = null, rewrite_replace = null
    }
    workspace_stream = {
      service       = "stream-service", priority = 132,
      regex_values  = ["^/api/v1/workspaces/[^/]+/(streams|studio-media|generation-artifacts|generation-jobs/[^/]+/artifacts)(?:/.*)?$"],
      rewrite_regex = null, rewrite_replace = null
    }
    platforms = {
      service       = "platform-connector-service", priority = 140,
      regex_values  = ["^/api/v1/platforms(?:/.*)?$"],
      rewrite_regex = "^/api/v1/platforms(?:/(.*))?/?$", rewrite_replace = "/$1"
    }
    workspace_platforms = {
      service       = "platform-connector-service", priority = 141,
      regex_values  = ["^/api/v1/workspaces/[^/]+/platforms(?:/.*)?$"],
      rewrite_regex = null, rewrite_replace = null
    }
    platform_webhooks = {
      service       = "platform-connector-service", priority = 142,
      regex_values  = ["^/(api/v1/)?webhooks?/(tiktok|facebook|instagram|youtube|twitch|shopee|lazada|zalo|x|linkedin|kick|custom)/?$"],
      rewrite_regex = null, rewrite_replace = null
    }
    ai_webhooks = {
      service       = "ai-connector-service", priority = 150,
      regex_values  = ["^/(api/v1/)?webhooks?/ai/events/?$"],
      rewrite_regex = null, rewrite_replace = null
    }
    generation_jobs = {
      service       = "ai-connector-service", priority = 151,
      regex_values  = ["^/api/v1/workspaces/[^/]+/generation/jobs(?:/.*)?$"],
      rewrite_regex = null, rewrite_replace = null
    }
    ai_runtime = {
      service       = "ai-connector-service", priority = 152,
      regex_values  = ["^/api/v1/workspaces/[^/]+/(ai-runtime|live-avatar)(?:/.*)?$"],
      rewrite_regex = null, rewrite_replace = null
    }
    ai = {
      service       = "ai-connector-service", priority = 153,
      regex_values  = ["^/api/v1/ai(?:/.*)?$"],
      rewrite_regex = "^/api/v1/ai(?:/(.*))?/?$", rewrite_replace = "/$1"
    }
    ai_operations = {
      service       = "ai-connector-service", priority = 154,
      regex_values  = ["^/api/v1/operations/ai-runtime/(capabilities|execute)$"],
      rewrite_regex = null, rewrite_replace = null
    }
    realtime = {
      service       = "realtime-gateway", priority = 160,
      regex_values  = ["^/api/v1/realtime(?:/.*)?$"],
      rewrite_regex = "^/api/v1/realtime(?:/(.*))?/?$", rewrite_replace = "/$1"
    }
    workspace_budget = {
      service       = "usage-service", priority = 170,
      regex_values  = ["^/api/v1/workspaces/[^/]+/budget/(summary|policy)/?$"],
      rewrite_regex = null, rewrite_replace = null
    }
    usage = {
      service       = "usage-service", priority = 171,
      regex_values  = ["^/api/v1/usage(?:/.*)?$"],
      rewrite_regex = "^/api/v1/usage(?:/(.*))?/?$", rewrite_replace = "/$1"
    }
    analytics = {
      service       = "analytics-service", priority = 180,
      regex_values  = ["^/api/v1/workspaces/[^/]+/analytics(?:/.*)?$"],
      rewrite_regex = null, rewrite_replace = null
    }
    workspace_moderation = {
      service       = "moderation-service", priority = 190,
      regex_values  = ["^/api/v1/workspaces/[^/]+/moderation(?:/.*)?$"],
      rewrite_regex = null, rewrite_replace = null
    }
    moderation = {
      service       = "moderation-service", priority = 191,
      regex_values  = ["^/api/v1/moderation(?:/.*)?$"],
      rewrite_regex = "^/api/v1/moderation(?:/(.*))?/?$", rewrite_replace = "/$1"
    }
    audit = {
      service       = "audit-service", priority = 200,
      regex_values  = ["^/api/v1/audit(?:/.*)?$"],
      rewrite_regex = "^/api/v1/audit(?:/(.*))?/?$", rewrite_replace = "/$1"
    }
    customer = {
      service       = "customer-service", priority = 210,
      regex_values  = ["^/api/v1/customer(?:/.*)?$", "^/api/v1/workspaces/[^/]+/billing(?:/.*)?$", "^/api/v1/workspaces/[^/]+/wallet/?$", "^/api/v1/workspaces/[^/]+/notifications(?:/.*)?$", "^/api/v1/workspaces/[^/]+/media-orders(?:/.*)?$"],
      rewrite_regex = null, rewrite_replace = null
    }
  }

  deployed_definitions = { for service, definition in local.all_definitions : service => definition if var.deploy_services }
  deployed_http        = { for service, definition in local.service_definitions : service => definition if var.deploy_services }

  common_environment = merge({
    APP_ENV                        = "production"
    AWS_REGION                     = var.aws_region
    AWS_STS_REGIONAL_ENDPOINTS     = "regional"
    LOG_LEVEL                      = "info"
    DB_MAX_OPEN_CONNS              = "2"
    DB_MIN_CONNS                   = "1"
    DB_CONN_MAX_LIFETIME           = "30m"
    RATE_LIMIT_GLOBAL_PER_MINUTE   = "300"
    RATE_LIMIT_FAIL_CLOSED         = "true"
    RATE_LIMIT_REDIS_PREFIX        = "livento:ratelimit"
    KAFKA_DLQ_ENABLED              = "true"
    OTEL_TRACING_ENABLED           = "false"
    OTEL_EXPORTER_OTLP_ENDPOINT    = "http://172.17.0.1:4318"
    OTEL_EXPORTER_OTLP_PROTOCOL    = "http/protobuf"
    OTEL_EXPORTER_OTLP_COMPRESSION = "gzip"
    OTEL_TRACE_SAMPLE_RATIO        = "0.01"
    OTEL_DEPLOYMENT_ENVIRONMENT    = var.environment
    AUDIT_LOG_PATH                 = "/tmp/livento-audit/audit.jsonl"
    AUDIT_LOG_SYNC                 = "true"
  }, var.shared_environment)

  managed_environment = var.deploy_services && var.enable_livekit_recording_role ? {
    stream-service = {
      LIVEKIT_RECORDING_REQUIRED                = "true"
      LIVEKIT_RECORDING_ASSUME_ROLE_ARN         = aws_iam_role.livekit_recording[0].arn
      LIVEKIT_RECORDING_ASSUME_ROLE_EXTERNAL_ID = var.livekit_egress_external_id
    }
  } : {}

  app_environments = {
    for service, definition in local.deployed_definitions : service => [
      for key in sort(keys(merge(
        local.common_environment,
        contains(keys(local.service_definitions), service) ? { PORT = tostring(local.service_definitions[service].port) } : {},
        lookup(var.service_environment, service, {}),
        lookup(local.managed_environment, service, {}),
        ))) : {
        name = key
        value = merge(
          local.common_environment,
          contains(keys(local.service_definitions), service) ? { PORT = tostring(local.service_definitions[service].port) } : {},
          lookup(var.service_environment, service, {}),
          lookup(local.managed_environment, service, {}),
        )[key]
      }
    ]
  }

  app_secrets = {
    for service, definition in local.deployed_definitions : service => [
      for key in sort(keys(lookup(var.service_secret_parameter_arns, service, {}))) : {
        name      = key
        valueFrom = var.service_secret_parameter_arns[service][key]
      }
    ]
  }
}
