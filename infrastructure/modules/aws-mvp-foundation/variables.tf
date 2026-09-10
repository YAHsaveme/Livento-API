variable "project_name" {
  description = "Short lowercase project identifier used in AWS resource names."
  type        = string

  validation {
    condition     = can(regex("^[a-z][a-z0-9-]{1,20}$", var.project_name))
    error_message = "project_name must be 2-21 lowercase alphanumeric or hyphen characters."
  }
}

variable "environment" {
  description = "Deployment environment name."
  type        = string
  default     = "production"
}

variable "availability_zones" {
  description = "Exactly two availability zones used by the public app and private database subnets."
  type        = list(string)

  validation {
    condition     = length(var.availability_zones) == 2 && length(distinct(var.availability_zones)) == 2
    error_message = "availability_zones must contain exactly two distinct zones."
  }
}

variable "vpc_cidr" {
  description = "IPv4 CIDR for the production VPC."
  type        = string
  default     = "10.42.0.0/16"
}

variable "public_subnet_cidrs" {
  description = "Two public subnet CIDRs for ALB and ECS container instances."
  type        = list(string)
  default     = ["10.42.0.0/20", "10.42.16.0/20"]

  validation {
    condition     = length(var.public_subnet_cidrs) == 2 && length(distinct(var.public_subnet_cidrs)) == 2
    error_message = "public_subnet_cidrs must contain exactly two distinct CIDRs."
  }
}

variable "database_subnet_cidrs" {
  description = "Two private database subnet CIDRs."
  type        = list(string)
  default     = ["10.42.128.0/24", "10.42.129.0/24"]

  validation {
    condition     = length(var.database_subnet_cidrs) == 2 && length(distinct(var.database_subnet_cidrs)) == 2
    error_message = "database_subnet_cidrs must contain exactly two distinct CIDRs."
  }
}

variable "cloudflare_ipv4_cidrs" {
  description = "Current Cloudflare IPv4 ranges allowed to reach the ALB."
  type        = set(string)

  validation {
    condition     = length(var.cloudflare_ipv4_cidrs) > 0 && !contains(var.cloudflare_ipv4_cidrs, "0.0.0.0/0")
    error_message = "Provide at least one Cloudflare IPv4 CIDR; 0.0.0.0/0 is forbidden."
  }
}

variable "cloudflare_ipv6_cidrs" {
  description = "Current Cloudflare IPv6 ranges allowed to reach the ALB."
  type        = set(string)

  validation {
    condition     = !contains(var.cloudflare_ipv6_cidrs, "::/0")
    error_message = "::/0 is forbidden for ALB ingress."
  }
}

variable "certificate_arn" {
  description = "Validated ACM certificate ARN for the production API hostname."
  type        = string

  validation {
    condition     = can(regex("^arn:[^:]+:acm:[^:]+:[0-9]{12}:certificate/.+$", var.certificate_arn))
    error_message = "certificate_arn must be a valid ACM certificate ARN."
  }
}

variable "frontend_origins" {
  description = "HTTPS origins allowed to upload directly to the private media bucket with presigned URLs."
  type        = set(string)

  validation {
    condition     = length(var.frontend_origins) > 0 && alltrue([for origin in var.frontend_origins : can(regex("^https://", origin))])
    error_message = "frontend_origins must contain at least one HTTPS origin."
  }
}

variable "app_instance_types" {
  description = "ARM64 instance types used by the Spot mixed instances policy."
  type        = list(string)
  default     = ["m7g.large", "m6g.large", "t4g.xlarge"]

  validation {
    condition     = length(var.app_instance_types) >= 2
    error_message = "At least two instance types are required for Spot capacity diversification."
  }
}

variable "app_capacity" {
  description = "Minimum, desired and maximum ECS container instance capacity."
  type = object({
    min     = number
    desired = number
    max     = number
  })
  default = { min = 1, desired = 1, max = 2 }

  validation {
    condition = (
      var.app_capacity.min >= 1 &&
      var.app_capacity.desired >= var.app_capacity.min &&
      var.app_capacity.max >= var.app_capacity.desired
    )
    error_message = "app_capacity must satisfy 1 <= min <= desired <= max."
  }
}

variable "database_instance_class" {
  description = "RDS instance class for the cost-optimized MVP."
  type        = string
  default     = "db.t4g.small"
}

variable "database_engine_version" {
  description = "Pinned PostgreSQL major/minor version supported in the selected region."
  type        = string
  default     = "17.6"
}

variable "database_ca_cert_identifier" {
  description = "RDS CA identifier used for managed server-certificate rotation."
  type        = string
  default     = "rds-ca-rsa2048-g1"
}

variable "database_multi_az" {
  description = "Enable RDS Multi-AZ when the availability SLO justifies the cost."
  type        = bool
  default     = false
}

variable "database_final_snapshot_identifier" {
  description = "Unique final snapshot identifier used if the database is deliberately destroyed."
  type        = string
}

variable "log_retention_days" {
  description = "CloudWatch retention for platform, flow and access logs."
  type        = number
  default     = 30
}

variable "monthly_budget_usd" {
  description = "Monthly AWS cost budget in USD. Set to zero to disable the budget resource."
  type        = number
  default     = 300
}

variable "budget_alert_email" {
  description = "Optional email subscriber for 70, 90 and 100 percent budget alerts."
  type        = string
  default     = null
  nullable    = true

  validation {
    condition     = var.budget_alert_email == null || can(regex("^[^@\\s]+@[^@\\s]+\\.[^@\\s]+$", var.budget_alert_email))
    error_message = "budget_alert_email must be null or a valid email address."
  }
}

variable "incident_alert_email" {
  description = "Optional email endpoint for encrypted operational incident and recovery notifications. The SNS subscription requires confirmation."
  type        = string
  default     = null
  nullable    = true

  validation {
    condition     = var.incident_alert_email == null || can(regex("^[^@\\s]+@[^@\\s]+\\.[^@\\s]+$", var.incident_alert_email))
    error_message = "incident_alert_email must be null or a valid email address."
  }
}

variable "database_connection_alarm_threshold" {
  description = "High PostgreSQL connection count threshold; tune after observing the selected instance class and pool limits."
  type        = number
  default     = 150

  validation {
    condition     = var.database_connection_alarm_threshold >= 10
    error_message = "database_connection_alarm_threshold must be at least 10."
  }
}

variable "database_freeable_memory_alarm_bytes" {
  description = "Low PostgreSQL freeable-memory threshold in bytes; tune from production baselines."
  type        = number
  default     = 268435456

  validation {
    condition     = var.database_freeable_memory_alarm_bytes >= 134217728
    error_message = "database_freeable_memory_alarm_bytes must be at least 128 MiB."
  }
}

variable "permissions_boundary_arn" {
  description = "Optional IAM permissions boundary for production roles."
  type        = string
  default     = null
  nullable    = true
}

variable "tags" {
  description = "Tags applied to all supported resources."
  type        = map(string)
  default     = {}
}
