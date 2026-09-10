output "vpc_id" {
  value = aws_vpc.this.id
}

output "public_subnet_ids" {
  value = aws_subnet.public[*].id
}

output "app_security_group_id" {
  value = aws_security_group.app.id
}

output "database_security_group_id" {
  value = aws_security_group.database.id
}

output "cluster_arn" {
  value = aws_ecs_cluster.this.arn
}

output "cluster_name" {
  value = aws_ecs_cluster.this.name
}

output "capacity_provider_name" {
  value = aws_ecs_capacity_provider.spot.name
}

output "https_listener_arn" {
  value = aws_lb_listener.https.arn
}

output "alb_dns_name" {
  value = aws_lb.api.dns_name
}

output "alb_zone_id" {
  value = aws_lb.api.zone_id
}

output "media_bucket_name" {
  value = aws_s3_bucket.media.id
}

output "media_bucket_arn" {
  value = aws_s3_bucket.media.arn
}

output "access_log_bucket_name" {
  value = aws_s3_bucket.access_logs.id
}

output "platform_kms_key_arn" {
  value = aws_kms_key.platform.arn
}

output "incident_topic_arn" {
  description = "Encrypted SNS topic receiving production alarm state changes."
  value       = aws_sns_topic.incidents.arn
}

output "operations_dashboard_name" {
  value = aws_cloudwatch_dashboard.platform.dashboard_name
}

output "database_address" {
  value = aws_db_instance.postgres.address
}

output "database_port" {
  value = aws_db_instance.postgres.port
}

output "database_master_secret_arn" {
  description = "AWS-managed bootstrap credential. Applications must use a separate least-privilege DATABASE_URL parameter."
  value       = aws_db_instance.postgres.master_user_secret[0].secret_arn
  sensitive   = true
}
