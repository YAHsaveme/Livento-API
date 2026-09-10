output "production_account_id" {
  description = "Backward-compatible account output. Use deployment_account_id for environment-neutral automation."
  value       = data.aws_caller_identity.current.account_id
}

output "production_region" {
  description = "Backward-compatible region output. Use deployment_region for environment-neutral automation."
  value       = data.aws_region.current.region
}

output "deployment_environment" {
  description = "Logical environment selected for resource names, telemetry and secret isolation."
  value       = var.deployment_environment
}

output "deployment_account_id" {
  description = "AWS account selected by the canonical environment root credentials."
  value       = data.aws_caller_identity.current.account_id
}

output "deployment_region" {
  description = "AWS region selected by the canonical environment root."
  value       = data.aws_region.current.region
}

output "ssm_parameter_prefix" {
  description = "Non-secret environment-scoped SSM hierarchy used by release automation."
  value       = local.ssm_prefix
}

output "api_alb_dns_name" {
  description = "Cloudflare origin target. Keep the DNS record proxied and HTTPS-only."
  value       = module.foundation.alb_dns_name
}

output "ecs_cluster_name" {
  value = module.foundation.cluster_name
}

output "media_bucket_name" {
  value = module.foundation.media_bucket_name
}

output "platform_kms_key_arn" {
  description = "KMS key used by the selected environment's SSM SecureString, data and application logs."
  value       = module.foundation.platform_kms_key_arn
}

output "incident_topic_arn" {
  description = "Encrypted SNS topic for alarm and recovery notifications."
  value       = module.foundation.incident_topic_arn
}

output "platform_operations_dashboard_name" {
  value = module.foundation.operations_dashboard_name
}

output "service_operations_dashboard_name" {
  value = module.services.operations_dashboard_name
}

output "livekit_recording_role_arn" {
  description = "Give this role ARN to LiveKit after its principal and external ID have been reviewed."
  value       = module.services.livekit_recording_role_arn
}

output "database_address" {
  value     = module.foundation.database_address
  sensitive = true
}

output "database_master_secret_arn" {
  description = "Bootstrap-only AWS-managed master secret; never inject it into app tasks."
  value       = module.foundation.database_master_secret_arn
  sensitive   = true
}

output "deployed_service_names" {
  value = module.services.service_names
}

output "data_node_private_dns_name" {
  value = var.enable_data_node ? module.data_node[0].private_dns_name : null
}

output "data_node_instance_id" {
  description = "SSM target for TLS health probes; null until the data node is enabled."
  value       = var.enable_data_node ? module.data_node[0].instance_id : null
}

output "data_node_volume_id" {
  description = "Persistent EBS volume covered by AWS Backup; null until the data node is enabled."
  value       = var.enable_data_node ? module.data_node[0].data_volume_id : null
}
