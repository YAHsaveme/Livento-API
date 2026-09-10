data "aws_partition" "current" {}

data "aws_iam_policy_document" "app_task" {
  for_each = local.deployed_definitions

  statement {
    sid    = "ECSExecChannels"
    effect = "Allow"
    actions = [
      "ssmmessages:CreateControlChannel",
      "ssmmessages:CreateDataChannel",
      "ssmmessages:OpenControlChannel",
      "ssmmessages:OpenDataChannel",
    ]
    resources = ["*"]
  }

  dynamic "statement" {
    for_each = each.key == "stream-service" ? [1] : []
    content {
      sid    = "StudioMediaBucket"
      effect = "Allow"
      actions = [
        "s3:ListBucketMultipartUploads",
      ]
      resources = [var.media_bucket_arn]
    }
  }

  dynamic "statement" {
    for_each = each.key == "stream-service" ? [1] : []
    content {
      sid    = "StudioMediaObjects"
      effect = "Allow"
      actions = [
        "s3:AbortMultipartUpload",
        "s3:GetObject",
        "s3:ListMultipartUploadParts",
        "s3:PutObject",
      ]
      resources = ["${var.media_bucket_arn}/*"]
    }
  }

  dynamic "statement" {
    for_each = each.key == "stream-service" ? [1] : []
    content {
      sid    = "StudioMediaKMS"
      effect = "Allow"
      actions = [
        "kms:Decrypt",
        "kms:Encrypt",
        "kms:GenerateDataKey",
      ]
      resources = [var.kms_key_arn]

      condition {
        test     = "StringEquals"
        variable = "kms:ViaService"
        values   = ["s3.${var.aws_region}.amazonaws.com"]
      }
    }
  }
}

module "roles" {
  for_each = local.deployed_definitions

  source = "../ecs-task-roles"

  service_name   = substr("${var.project_name}-${var.environment}-${each.key}", 0, 41)
  parameter_arns = toset(values(lookup(var.service_secret_parameter_arns, each.key, {})))
  secret_arns    = var.registry_credentials_secret_arn == null ? [] : [var.registry_credentials_secret_arn]
  kms_key_arns = concat(
    length(lookup(var.service_secret_parameter_arns, each.key, {})) > 0 ? [var.kms_key_arn] : [],
    var.registry_credentials_secret_arn == null ? [] : [var.kms_key_arn],
  )
  task_policy_json         = data.aws_iam_policy_document.app_task[each.key].json
  permissions_boundary_arn = var.permissions_boundary_arn
  tags                     = var.tags
}

module "otel_role" {
  count = var.deploy_services ? 1 : 0

  source = "../ecs-task-roles"

  service_name             = substr("${var.project_name}-${var.environment}-otel", 0, 41)
  parameter_arns           = [var.otel_config_parameter_arn]
  kms_key_arns             = [var.kms_key_arn]
  enable_xray_write        = true
  permissions_boundary_arn = var.permissions_boundary_arn
  tags                     = var.tags
}
