variable "aws_region" {
  description = "AWS region approved by ADR 0003."
  type        = string
  default     = "ap-northeast-2"
}

variable "project_name" {
  type    = string
  default = "livento"
}

variable "deployment_environment" {
  description = "Logical infrastructure environment. Both values run application processes with production security controls."
  type        = string
  default     = "production"

  validation {
    condition     = contains(["production", "staging"], var.deployment_environment)
    error_message = "deployment_environment must be production or staging."
  }
}

variable "availability_zones" {
  description = "Optional explicit two-zone selection; defaults to the first two available zones."
  type        = list(string)
  default     = []

  validation {
    condition     = length(var.availability_zones) == 0 || (length(var.availability_zones) == 2 && length(distinct(var.availability_zones)) == 2)
    error_message = "availability_zones must be empty or contain exactly two distinct zones."
  }
}

variable "vpc_cidr" {
  type    = string
  default = "10.42.0.0/16"
}

variable "public_subnet_cidrs" {
  type    = list(string)
  default = ["10.42.0.0/20", "10.42.16.0/20"]
}

variable "database_subnet_cidrs" {
  type    = list(string)
  default = ["10.42.128.0/24", "10.42.129.0/24"]
}

variable "cloudflare_ipv4_cidrs" {
  description = "Optional override. Null fetches current ranges from Cloudflare over HTTPS and fails closed if unavailable."
  type        = set(string)
  default     = null
  nullable    = true
}

variable "cloudflare_ipv6_cidrs" {
  description = "Optional override. Null fetches current ranges from Cloudflare over HTTPS and fails closed if unavailable."
  type        = set(string)
  default     = null
  nullable    = true
}

variable "cloudflare_origin_verify_token" {
  description = "Base64url secret set by Cloudflare on origin requests. Supply via TF_VAR_cloudflare_origin_verify_token, never a committed tfvars file."
  type        = string
  sensitive   = true
  default     = ""

  validation {
    condition     = var.cloudflare_origin_verify_token == "" || can(regex("^[A-Za-z0-9_-]{43,128}$", var.cloudflare_origin_verify_token))
    error_message = "cloudflare_origin_verify_token must be empty or a 43-128 character base64url secret."
  }
}

variable "certificate_arn" {
  description = "Validated ACM certificate ARN for the selected API hostname in ap-northeast-2."
  type        = string
}

variable "public_api_url" {
  type    = string
  default = "https://api.livento.me"

  validation {
    condition     = can(regex("^https://[A-Za-z0-9.-]+(?::[0-9]{1,5})?/?$", var.public_api_url))
    error_message = "public_api_url must be an HTTPS origin without a path, query or fragment."
  }
}

variable "public_web_url" {
  type    = string
  default = "https://livento.me"

  validation {
    condition     = can(regex("^https://[A-Za-z0-9.-]+(?::[0-9]{1,5})?/?$", var.public_web_url))
    error_message = "public_web_url must be an HTTPS origin without a path, query or fragment."
  }
}

variable "frontend_origins" {
  type    = set(string)
  default = ["https://livento.me", "https://www.livento.me"]

  validation {
    condition = length(var.frontend_origins) > 0 && alltrue([
      for origin in var.frontend_origins : can(regex("^https://[A-Za-z0-9.-]+(?::[0-9]{1,5})?/?$", origin))
    ])
    error_message = "frontend_origins must contain one or more HTTPS origins without paths, queries or fragments."
  }
}

variable "broadcast_rtmp_allowed_host_suffixes" {
  description = "Explicit provider-issued RTMP/RTMPS ingest hostname suffixes. Empty fails closed."
  type        = set(string)
  default     = []

  validation {
    condition = alltrue([
      for suffix in var.broadcast_rtmp_allowed_host_suffixes :
      trimspace(suffix) != "" &&
      !strcontains(suffix, "://") &&
      !strcontains(suffix, "/") &&
      !strcontains(suffix, "*")
    ])
    error_message = "RTMP allowlist entries must be exact hostname suffixes without scheme, path or wildcard."
  }
}

variable "livekit_url" {
  description = "LiveKit Cloud HTTPS or WSS endpoint."
  type        = string
}

variable "enable_livekit_recording_role" {
  description = "Create and verify the LiveKit recording role before deploy_services is enabled."
  type        = bool
  default     = false
}

variable "livekit_egress_principal_arn" {
  description = "AWS account root or role ARN supplied by LiveKit for the Egress AssumeRole integration."
  type        = string
  default     = ""

  validation {
    condition     = var.livekit_egress_principal_arn == "" || can(regex("^arn:[^:]+:iam::[0-9]{12}:(root|role/[A-Za-z0-9+=,.@_/-]{1,512})$", var.livekit_egress_principal_arn))
    error_message = "livekit_egress_principal_arn must be empty or a valid AWS account root/role ARN supplied by LiveKit."
  }
}

variable "livekit_egress_external_id" {
  description = "External ID supplied by LiveKit. Pass it through protected TF_VAR_livekit_egress_external_id configuration."
  type        = string
  sensitive   = true
  default     = ""

  validation {
    condition = var.livekit_egress_external_id == "" || (
      length(var.livekit_egress_external_id) >= 16 &&
      length(var.livekit_egress_external_id) <= 1224 &&
      can(regex("^[A-Za-z0-9+=,.@:/_-]+$", var.livekit_egress_external_id))
    )
    error_message = "livekit_egress_external_id must be empty or 16-1224 AWS-supported non-whitespace characters."
  }
}

variable "studio_layout_url" {
  description = "Public HTTPS URL rendered by LiveKit Egress for managed studio layouts."
  type        = string
  default     = "https://livento.me/studio-layout.html"

  validation {
    condition     = can(regex("^https://[A-Za-z0-9.-]+(?::[0-9]{1,5})?/.+$", var.studio_layout_url))
    error_message = "studio_layout_url must be a public HTTPS URL with a path."
  }
}

variable "ai_runtime_base_url" {
  description = "TLS-protected upstream AI Runtime URL; the upstream repository remains read-only."
  type        = string
}

variable "app_instance_types" {
  type    = list(string)
  default = ["m7g.large", "m6g.large", "t4g.xlarge"]
}

variable "app_capacity" {
  type = object({
    min     = number
    desired = number
    max     = number
  })
  default = { min = 1, desired = 1, max = 2 }
}

variable "database_instance_class" {
  type    = string
  default = "db.t4g.small"
}

variable "database_engine_version" {
  type    = string
  default = "17.6"
}

variable "database_ca_cert_identifier" {
  description = "RDS CA pinned for certificate verification and managed server-certificate rotation."
  type        = string
  default     = "rds-ca-rsa2048-g1"

  validation {
    condition     = contains(["rds-ca-rsa2048-g1", "rds-ca-rsa4096-g1", "rds-ca-ecc384-g1"], var.database_ca_cert_identifier)
    error_message = "database_ca_cert_identifier must be a current AWS RDS G1 root CA."
  }
}

variable "database_multi_az" {
  type    = bool
  default = false
}

variable "database_final_snapshot_identifier" {
  type = string
}

variable "incident_alert_email" {
  description = "Optional confirmed email endpoint for encrypted incident and recovery alerts."
  type        = string
  default     = null
  nullable    = true

  validation {
    condition     = var.incident_alert_email == null || can(regex("^[^@\\s]+@[^@\\s]+\\.[^@\\s]+$", var.incident_alert_email))
    error_message = "incident_alert_email must be null or a valid email address."
  }
}

variable "database_connection_alarm_threshold" {
  description = "Reviewed high-connection threshold for PostgreSQL; tune after load-test baselines."
  type        = number
  default     = 150
}

variable "database_freeable_memory_alarm_bytes" {
  description = "Reviewed low freeable-memory threshold for PostgreSQL, in bytes."
  type        = number
  default     = 268435456
}

variable "enable_data_node" {
  description = "Provision the encrypted On-Demand Redis/Kafka/ClickHouse node after its SSM parameters exist."
  type        = bool
  default     = false
}

variable "external_data_plane_acknowledged" {
  description = "Explicit acknowledgement that Redis, Kafka and ClickHouse are supplied externally with equivalent TLS, auth, backup and network controls."
  type        = bool
  default     = false
}

variable "data_node_instance_type" {
  type    = string
  default = "m7g.xlarge"
}

variable "data_node_volume_size_gib" {
  type    = number
  default = 300
}

variable "data_node_backup_retention_days" {
  type    = number
  default = 14
}

variable "deploy_services" {
  type    = bool
  default = false
}

variable "image_refs" {
  description = "Map from all 13 runtime process names to immutable image@sha256 references from CD."
  type        = map(string)
  default     = {}
}

variable "registry_credentials_secret_arn" {
  description = "Optional Secrets Manager ARN used only by the ECS agent to pull private GHCR images."
  type        = string
  default     = null
  nullable    = true
}

variable "additional_service_parameter_names" {
  description = "Optional external-provider SSM parameter names by service and environment variable."
  type        = map(map(string))
  default     = {}
}

variable "shared_environment" {
  description = "Additional non-secret environment values shared by all processes."
  type        = map(string)
  default     = {}
}

variable "service_environment" {
  description = "Additional non-secret environment values by process."
  type        = map(map(string))
  default     = {}
}

variable "log_retention_days" {
  type    = number
  default = 30
}

variable "monthly_budget_usd" {
  type    = number
  default = 300
}

variable "budget_alert_email" {
  type     = string
  default  = null
  nullable = true
}

variable "permissions_boundary_arn" {
  type     = string
  default  = null
  nullable = true
}

variable "tags" {
  type    = map(string)
  default = {}
}
