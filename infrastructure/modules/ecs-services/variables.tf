variable "deploy_services" {
  description = "Create ECS workload resources only after immutable images and external SSM parameters are ready."
  type        = bool
  default     = false
}

variable "project_name" {
  type = string
}

variable "environment" {
  type    = string
  default = "production"
}

variable "aws_region" {
  type = string
}

variable "vpc_id" {
  type = string
}

variable "cluster_arn" {
  type = string
}

variable "cluster_name" {
  type = string
}

variable "capacity_provider_name" {
  type = string
}

variable "https_listener_arn" {
  type = string
}

variable "cloudflare_origin_verify_token" {
  description = "Base64url secret injected by a Cloudflare request-header transform and required by every application route."
  type        = string
  sensitive   = true
  default     = ""

  validation {
    condition     = var.cloudflare_origin_verify_token == "" || can(regex("^[A-Za-z0-9_-]{43,128}$", var.cloudflare_origin_verify_token))
    error_message = "cloudflare_origin_verify_token must be empty or a 43-128 character base64url secret."
  }
}

check "cloudflare_origin_verification" {
  assert {
    condition     = !var.deploy_services || can(regex("^[A-Za-z0-9_-]{43,128}$", var.cloudflare_origin_verify_token))
    error_message = "cloudflare_origin_verify_token must be configured before application routes are deployed."
  }
}

variable "image_refs" {
  description = "All 13 service image references pinned by sha256 digest."
  type        = map(string)
  default     = {}
}

variable "registry_credentials_secret_arn" {
  description = "Optional Secrets Manager ARN containing private registry credentials for ECS image pulls."
  type        = string
  default     = null
  nullable    = true
}

variable "service_environment" {
  description = "Non-secret environment variables by service. Shared values are merged into every service."
  type        = map(map(string))
  default     = {}
}

variable "shared_environment" {
  description = "Non-secret environment variables injected into every runtime process."
  type        = map(string)
  default     = {}
}

variable "service_secret_parameter_arns" {
  description = "Exact SSM parameter ARN by service and environment variable name. Values are never read into Terraform state."
  type        = map(map(string))
  default     = {}
}

variable "otel_config_parameter_arn" {
  description = "SecureString ARN containing the privacy-filtered ADOT Collector configuration."
  type        = string
  default     = null
  nullable    = true
}

variable "otel_collector_image" {
  description = "AWS Distro for OpenTelemetry image pinned by digest."
  type        = string
  default     = "public.ecr.aws/aws-observability/aws-otel-collector:v0.49.0@sha256:d2bdfff2c377c3d71d78bd5d9ce9862fd535b12134a5739d87a07801297cf9fd"

  validation {
    condition     = can(regex("@sha256:[0-9a-f]{64}$", var.otel_collector_image))
    error_message = "otel_collector_image must be pinned by sha256 digest."
  }
}

variable "kms_key_arn" {
  description = "KMS key used by SSM parameters, media storage and ECS Exec logs."
  type        = string
}

variable "media_bucket_arn" {
  type = string
}

variable "enable_livekit_recording_role" {
  description = "Provision the protected LiveKit recording role before application service cutover."
  type        = bool
  default     = false
}

variable "livekit_egress_principal_arn" {
  description = "Reviewed LiveKit Cloud AWS principal allowed to assume the managed recording upload role."
  type        = string
  default     = ""

  validation {
    condition     = var.livekit_egress_principal_arn == "" || can(regex("^arn:[^:]+:iam::[0-9]{12}:(root|role/[A-Za-z0-9+=,.@_/-]{1,512})$", var.livekit_egress_principal_arn))
    error_message = "livekit_egress_principal_arn must be empty or a valid AWS account root/role ARN supplied by LiveKit."
  }
}

variable "livekit_egress_external_id" {
  description = "External ID supplied by LiveKit for confused-deputy protection."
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

check "livekit_managed_recording" {
  assert {
    condition = !var.enable_livekit_recording_role || (
      var.livekit_egress_principal_arn != "" &&
      length(var.livekit_egress_external_id) >= 16
    )
    error_message = "LiveKit's reviewed AWS principal and external ID are required before creating the managed recording role."
  }

  assert {
    condition     = !var.deploy_services || var.enable_livekit_recording_role
    error_message = "Create and verify the managed LiveKit recording role before deploying application services."
  }
}

variable "app_security_group_id" {
  type = string
}

variable "alarm_topic_arn" {
  description = "Encrypted SNS topic used for production alarm and recovery notifications."
  type        = string
  default     = null
  nullable    = true

  validation {
    condition     = var.alarm_topic_arn == null || can(regex("^arn:[^:]+:sns:[^:]+:[0-9]{12}:[A-Za-z0-9_-]+$", var.alarm_topic_arn))
    error_message = "alarm_topic_arn must be null or a valid SNS topic ARN."
  }
}

variable "log_retention_days" {
  type    = number
  default = 30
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
