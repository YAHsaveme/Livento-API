variable "aws_region" {
  description = "AWS region used by the foundation identity stack."
  type        = string

  validation {
    condition     = can(regex("^[a-z]{2}(?:-gov)?-[a-z]+-\\d$", var.aws_region))
    error_message = "aws_region must be a valid AWS region identifier."
  }
}

variable "project_name" {
  description = "Project identifier used in IAM names and tags."
  type        = string
  default     = "livento"

  validation {
    condition     = can(regex("^[a-z][a-z0-9-]{1,30}$", var.project_name))
    error_message = "project_name must be lowercase alphanumeric with optional hyphens."
  }
}

variable "github_repository" {
  description = "Exact GitHub repository in owner/name format."
  type        = string

  validation {
    condition     = can(regex("^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$", var.github_repository))
    error_message = "github_repository must use exact owner/name format."
  }
}

variable "github_owner_id" {
  description = "Immutable numeric GitHub organization or user owner ID used in the OIDC subject claim."
  type        = string

  validation {
    condition     = can(regex("^[1-9][0-9]*$", var.github_owner_id))
    error_message = "github_owner_id must be the immutable non-zero numeric GitHub owner ID."
  }
}

variable "github_repository_id" {
  description = "Immutable numeric GitHub repository ID used in the OIDC subject claim."
  type        = string

  validation {
    condition     = can(regex("^[1-9][0-9]*$", var.github_repository_id))
    error_message = "github_repository_id must be the immutable non-zero numeric GitHub repository ID."
  }
}

variable "github_environment" {
  description = "Protected GitHub Environment encoded into the OIDC subject."
  type        = string
  default     = "production"

  validation {
    condition     = can(regex("^[a-z][a-z0-9-]{1,30}$", var.github_environment))
    error_message = "github_environment must be a lowercase protected environment name."
  }
}

variable "create_github_oidc_provider" {
  description = "Create the account-wide GitHub OIDC provider. Set false when it already exists."
  type        = bool
  default     = true
}

variable "existing_github_oidc_provider_arn" {
  description = "Existing account-wide GitHub OIDC provider ARN when creation is disabled."
  type        = string
  default     = ""
}

variable "state_bucket_arn" {
  description = "Terraform state bucket ARN from the state bootstrap stack."
  type        = string

  validation {
    condition     = can(regex("^arn:[^:]+:s3:::[a-z0-9][a-z0-9.-]+$", var.state_bucket_arn))
    error_message = "state_bucket_arn must be an S3 bucket ARN."
  }
}

variable "state_kms_key_arn" {
  description = "KMS key ARN that encrypts Terraform state."
  type        = string

  validation {
    condition     = can(regex("^arn:[^:]+:kms:[^:]+:[0-9]{12}:key/.+$", var.state_kms_key_arn))
    error_message = "state_kms_key_arn must be a KMS key ARN."
  }
}

variable "terraform_state_prefixes" {
  description = "Exact S3 object prefixes the GitHub role may read and update."
  type        = set(string)
  default     = ["livento/production/"]

  validation {
    condition = alltrue([
      for prefix in var.terraform_state_prefixes :
      can(regex("^[A-Za-z0-9_.-]+(?:/[A-Za-z0-9_.-]+)*/$", prefix))
    ])
    error_message = "Each state prefix must be relative, wildcard-free and end with a slash."
  }
}

variable "deployment_policy_arns" {
  description = "Reviewed customer-managed policies attached to the GitHub Terraform role."
  type        = set(string)
  default     = []
}

variable "permissions_boundary_arn" {
  description = "Optional IAM permissions boundary for the GitHub Terraform role."
  type        = string
  default     = null
  nullable    = true

  validation {
    condition = (
      var.permissions_boundary_arn == null ||
      can(regex("^arn:[^:]+:iam::[0-9]{12}:policy/[A-Za-z0-9+=,.@_/-]+$", var.permissions_boundary_arn))
    )
    error_message = "permissions_boundary_arn must be a customer-managed IAM policy ARN when set."
  }
}

variable "tags" {
  description = "Additional tags applied to foundation identity resources."
  type        = map(string)
  default     = {}
}

check "github_oidc_provider_source" {
  assert {
    condition = (
      var.create_github_oidc_provider ||
      can(regex("^arn:[^:]+:iam::[0-9]{12}:oidc-provider/token\\.actions\\.githubusercontent\\.com$", var.existing_github_oidc_provider_arn))
    )
    error_message = "Provide the existing GitHub OIDC provider ARN when creation is disabled."
  }
}
