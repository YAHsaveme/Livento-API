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

variable "vpc_cidr" {
  type = string
}

variable "subnet_id" {
  type = string
}

variable "app_security_group_id" {
  type = string
}

variable "kms_key_arn" {
  type = string
}

variable "instance_type" {
  type    = string
  default = "m7g.xlarge"
}

variable "data_volume_size_gib" {
  type    = number
  default = 300
}

variable "parameter_names" {
  description = "Exact SSM parameter names consumed by the bootstrap process."
  type        = map(string)
}

variable "parameter_prefix" {
  description = "Environment-scoped SSM prefix passed to the bootstrap process."
  type        = string

  validation {
    condition     = can(regex("^/[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+/data-node$", var.parameter_prefix))
    error_message = "parameter_prefix must be an absolute, environment-scoped /project/environment/data-node SSM path."
  }
}

variable "redis_image" {
  type    = string
  default = "redis:7.4.5-alpine@sha256:bb186d083732f669da90be8b0f975a37812b15e913465bb14d845db72a4e3e08"
}

variable "kafka_image" {
  type    = string
  default = "apache/kafka:4.0.0@sha256:3f7b939115cd4872e9cee9369d80bd69712fde55f9902f46d793f64848dedc75"
}

variable "clickhouse_image" {
  type    = string
  default = "clickhouse/clickhouse-server:25.8-alpine@sha256:1719fc741a47bdb3827e7a28c1104561efbef6e5e0fbd8a7b023bc5ccd035542"
}

variable "backup_retention_days" {
  type    = number
  default = 14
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
