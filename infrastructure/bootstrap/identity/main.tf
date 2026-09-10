data "aws_caller_identity" "current" {}

locals {
  github_repository_parts = split("/", var.github_repository)
  github_repository_subject = format(
    "%s@%s/%s@%s",
    local.github_repository_parts[0],
    var.github_owner_id,
    local.github_repository_parts[1],
    var.github_repository_id,
  )
  github_subject = "repo:${local.github_repository_subject}:environment:${var.github_environment}"
  github_oidc_provider_arn = var.create_github_oidc_provider ? (
    aws_iam_openid_connect_provider.github[0].arn
  ) : var.existing_github_oidc_provider_arn
  terraform_role_name = substr("${var.project_name}-github-terraform-${var.github_environment}", 0, 64)
  state_object_arns = [
    for prefix in var.terraform_state_prefixes : "${var.state_bucket_arn}/${prefix}*"
  ]
  state_lock_arns = [
    for prefix in var.terraform_state_prefixes : "${var.state_bucket_arn}/${prefix}*.tflock"
  ]
}

resource "aws_iam_openid_connect_provider" "github" {
  count = var.create_github_oidc_provider ? 1 : 0

  url            = "https://token.actions.githubusercontent.com"
  client_id_list = ["sts.amazonaws.com"]

  lifecycle {
    prevent_destroy = true
  }
}

data "aws_iam_policy_document" "github_terraform_trust" {
  statement {
    sid     = "GitHubProtectedEnvironment"
    effect  = "Allow"
    actions = ["sts:AssumeRoleWithWebIdentity"]

    principals {
      type        = "Federated"
      identifiers = [local.github_oidc_provider_arn]
    }

    condition {
      test     = "StringEquals"
      variable = "token.actions.githubusercontent.com:aud"
      values   = ["sts.amazonaws.com"]
    }

    condition {
      test     = "StringEquals"
      variable = "token.actions.githubusercontent.com:sub"
      values   = [local.github_subject]
    }
  }
}

resource "aws_iam_role" "github_terraform" {
  name                 = local.terraform_role_name
  assume_role_policy   = data.aws_iam_policy_document.github_terraform_trust.json
  max_session_duration = 3600
  permissions_boundary = var.permissions_boundary_arn

  lifecycle {
    prevent_destroy = true

    precondition {
      condition = alltrue([
        for prefix in var.terraform_state_prefixes :
        startswith(prefix, "${var.project_name}/${var.github_environment}/")
      ])
      error_message = "Every Terraform state prefix must be scoped to project/environment/."
    }

    precondition {
      condition     = length(var.deployment_policy_arns) == 0 || var.permissions_boundary_arn != null
      error_message = "A permissions boundary is required before attaching deployment policies."
    }
  }
}

data "aws_iam_policy_document" "terraform_state_access" {
  statement {
    sid       = "ListApprovedStatePrefixes"
    effect    = "Allow"
    actions   = ["s3:ListBucket"]
    resources = [var.state_bucket_arn]

    condition {
      test     = "StringLike"
      variable = "s3:prefix"
      values = [
        for prefix in var.terraform_state_prefixes : "${prefix}*"
      ]
    }
  }

  statement {
    sid       = "ReadWriteStateObjects"
    effect    = "Allow"
    actions   = ["s3:GetObject", "s3:PutObject"]
    resources = local.state_object_arns
  }

  statement {
    sid       = "ManageNativeStateLocks"
    effect    = "Allow"
    actions   = ["s3:GetObject", "s3:PutObject", "s3:DeleteObject"]
    resources = local.state_lock_arns
  }

  statement {
    sid    = "UseStateEncryptionKey"
    effect = "Allow"
    actions = [
      "kms:Decrypt",
      "kms:DescribeKey",
      "kms:Encrypt",
      "kms:GenerateDataKey",
    ]
    resources = [var.state_kms_key_arn]
  }
}

resource "aws_iam_role_policy" "terraform_state_access" {
  name   = "terraform-state-access"
  role   = aws_iam_role.github_terraform.id
  policy = data.aws_iam_policy_document.terraform_state_access.json
}

resource "aws_iam_role_policy_attachment" "deployment" {
  for_each = var.deployment_policy_arns

  role       = aws_iam_role.github_terraform.name
  policy_arn = each.value
}
