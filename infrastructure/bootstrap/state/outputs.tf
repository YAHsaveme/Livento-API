output "state_bucket_name" {
  description = "S3 bucket used by partial Terraform backend configurations."
  value       = aws_s3_bucket.terraform_state.id
}

output "state_bucket_arn" {
  description = "ARN used by least-privilege state access policies."
  value       = aws_s3_bucket.terraform_state.arn
}

output "state_kms_key_arn" {
  description = "KMS key ARN supplied to Terraform S3 backends."
  value       = aws_kms_key.terraform_state.arn
}

output "bootstrap_account_id" {
  description = "AWS account verified during foundation bootstrap."
  value       = data.aws_caller_identity.current.account_id
}
