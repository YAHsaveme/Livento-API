data "aws_partition" "current" {}
data "aws_region" "current" {}

locals {
  execution_role_name = substr("${var.service_name}-execution", 0, 64)
  task_role_name      = substr("${var.service_name}-task", 0, 64)
  has_secret_access   = length(var.parameter_arns) + length(var.secret_arns) + length(var.kms_key_arns) > 0
}

data "aws_iam_policy_document" "ecs_tasks_trust" {
  statement {
    sid     = "ECSTasks"
    effect  = "Allow"
    actions = ["sts:AssumeRole"]

    principals {
      type        = "Service"
      identifiers = ["ecs-tasks.amazonaws.com"]
    }
  }
}

resource "aws_iam_role" "execution" {
  name                 = local.execution_role_name
  assume_role_policy   = data.aws_iam_policy_document.ecs_tasks_trust.json
  permissions_boundary = var.permissions_boundary_arn
  tags                 = merge(var.tags, { RolePurpose = "ecs-task-execution" })
}

resource "aws_iam_role_policy_attachment" "execution_managed" {
  role       = aws_iam_role.execution.name
  policy_arn = "arn:${data.aws_partition.current.partition}:iam::aws:policy/service-role/AmazonECSTaskExecutionRolePolicy"
}

data "aws_iam_policy_document" "execution_secrets" {
  count = local.has_secret_access ? 1 : 0

  dynamic "statement" {
    for_each = length(var.parameter_arns) > 0 ? [1] : []
    content {
      sid       = "ReadTaskDefinitionParameters"
      effect    = "Allow"
      actions   = ["ssm:GetParameters"]
      resources = var.parameter_arns
    }
  }

  dynamic "statement" {
    for_each = length(var.secret_arns) > 0 ? [1] : []
    content {
      sid       = "ReadTaskDefinitionSecrets"
      effect    = "Allow"
      actions   = ["secretsmanager:GetSecretValue"]
      resources = var.secret_arns
    }
  }

  dynamic "statement" {
    for_each = length(var.kms_key_arns) > 0 ? [1] : []
    content {
      sid       = "DecryptInjectedConfiguration"
      effect    = "Allow"
      actions   = ["kms:Decrypt"]
      resources = var.kms_key_arns

      condition {
        test     = "StringEquals"
        variable = "kms:ViaService"
        values = [
          "secretsmanager.${data.aws_region.current.region}.amazonaws.com",
          "ssm.${data.aws_region.current.region}.amazonaws.com",
        ]
      }
    }
  }
}

resource "aws_iam_role_policy" "execution_secrets" {
  count = local.has_secret_access ? 1 : 0

  name   = "task-definition-secret-injection"
  role   = aws_iam_role.execution.id
  policy = data.aws_iam_policy_document.execution_secrets[0].json
}

resource "aws_iam_role" "task" {
  name                 = local.task_role_name
  assume_role_policy   = data.aws_iam_policy_document.ecs_tasks_trust.json
  permissions_boundary = var.permissions_boundary_arn
  tags                 = merge(var.tags, { RolePurpose = "ecs-application-task" })
}

resource "aws_iam_role_policy" "task" {
  count = var.task_policy_json == null ? 0 : 1

  name   = "application-runtime"
  role   = aws_iam_role.task.id
  policy = var.task_policy_json
}

data "aws_iam_policy_document" "xray_write" {
  count = var.enable_xray_write ? 1 : 0

  statement {
    sid    = "WriteTracesToXRay"
    effect = "Allow"
    actions = [
      "xray:PutTelemetryRecords",
      "xray:PutTraceSegments",
    ]
    resources = ["*"]
  }
}

resource "aws_iam_role_policy" "xray_write" {
  count = var.enable_xray_write ? 1 : 0

  name   = "xray-write"
  role   = aws_iam_role.task.id
  policy = data.aws_iam_policy_document.xray_write[0].json
}
