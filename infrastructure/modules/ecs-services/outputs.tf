output "service_names" {
  value = sort(keys(aws_ecs_service.service))
}

output "target_group_arns" {
  value = { for service, target_group in aws_lb_target_group.service : service => target_group.arn }
}

output "task_role_arns" {
  value = { for service, role in module.roles : service => role.task_role_arn }
}

output "operations_dashboard_name" {
  value = var.deploy_services ? aws_cloudwatch_dashboard.services[0].dashboard_name : null
}

output "livekit_recording_role_arn" {
  description = "Role LiveKit Egress assumes for write-only access to the managed recordings prefix."
  value       = var.enable_livekit_recording_role ? aws_iam_role.livekit_recording[0].arn : null
}
