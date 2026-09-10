output "execution_role_arn" {
  description = "ECS agent role for image pulls, logs and task-definition secret injection."
  value       = aws_iam_role.execution.arn
}

output "task_role_arn" {
  description = "Application container role; empty by default until runtime capabilities are declared."
  value       = aws_iam_role.task.arn
}
