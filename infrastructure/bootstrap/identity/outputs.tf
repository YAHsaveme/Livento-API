output "github_terraform_role_arn" {
  description = "Repository variable AWS_TERRAFORM_ROLE_ARN for OIDC workflows."
  value       = aws_iam_role.github_terraform.arn
}

output "github_oidc_provider_arn" {
  description = "Account-wide GitHub Actions OIDC provider ARN."
  value       = local.github_oidc_provider_arn
}

output "github_oidc_subject" {
  description = "Exact protected-environment subject trusted by AWS."
  value       = local.github_subject
}

output "foundation_account_id" {
  description = "AWS account verified while creating the OIDC role."
  value       = data.aws_caller_identity.current.account_id
}
