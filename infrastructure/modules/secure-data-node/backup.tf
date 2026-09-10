resource "aws_backup_vault" "data" {
  name        = local.name
  kms_key_arn = var.kms_key_arn
  tags        = var.tags
}

resource "aws_backup_plan" "data" {
  name = "${local.name}-daily"

  rule {
    rule_name         = "daily-ebs"
    target_vault_name = aws_backup_vault.data.name
    schedule          = "cron(0 18 * * ? *)"
    start_window      = 60
    completion_window = 180

    lifecycle {
      delete_after = var.backup_retention_days
    }

    recovery_point_tags = merge(var.tags, { BackupClass = "daily" })
  }

  tags = var.tags
}

resource "aws_backup_selection" "data" {
  name         = "${local.name}-ebs"
  iam_role_arn = aws_iam_role.backup.arn
  plan_id      = aws_backup_plan.data.id
  resources    = [aws_ebs_volume.data.arn]
}
