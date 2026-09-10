variable "service_name" {
  description = "Stable service name used for the execution and application task roles."
  type        = string

  validation {
    condition     = can(regex("^[a-z][a-z0-9-]{1,40}$", var.service_name))
    error_message = "service_name must be lowercase alphanumeric with optional hyphens."
  }
}

variable "parameter_arns" {
  description = "Exact SSM Parameter Store ARNs referenced by the ECS task definition."
  type        = set(string)
  default     = []
}

variable "secret_arns" {
  description = "Exact Secrets Manager ARNs referenced by the ECS task definition."
  type        = set(string)
  default     = []
}

variable "kms_key_arns" {
  description = "Customer-managed KMS key ARNs needed to decrypt injected parameters or secrets."
  type        = set(string)
  default     = []
}

variable "task_policy_json" {
  description = "Optional least-privilege application policy. Secret injection permissions do not belong here."
  type        = string
  default     = null
  nullable    = true
}

variable "enable_xray_write" {
  description = "Grant the shared application/ADOT task role the minimum write actions required by the AWS X-Ray exporter."
  type        = bool
  default     = false
}

variable "permissions_boundary_arn" {
  description = "Optional permissions boundary applied to both ECS roles."
  type        = string
  default     = null
  nullable    = true
}

variable "tags" {
  description = "Tags applied to both ECS roles."
  type        = map(string)
  default     = {}
}
