mock_provider "aws" {
  override_data {
    target = data.aws_caller_identity.current
    values = {
      account_id = "123456789012"
      arn        = "arn:aws:iam::123456789012:role/test-runner"
      user_id    = "test-runner"
    }
  }

  override_data {
    target = data.aws_iam_policy_document.github_terraform_trust
    values = {
      json = "{\"Version\":\"2012-10-17\",\"Statement\":[]}"
    }
  }

  override_data {
    target = data.aws_iam_policy_document.terraform_state_access
    values = {
      json = "{\"Version\":\"2012-10-17\",\"Statement\":[]}"
    }
  }
}

variables {
  aws_region                        = "ap-southeast-1"
  project_name                      = "livento"
  github_repository                 = "livento-company/livento"
  github_owner_id                   = "123456"
  github_repository_id              = "789012"
  github_environment                = "production"
  create_github_oidc_provider       = false
  existing_github_oidc_provider_arn = "arn:aws:iam::123456789012:oidc-provider/token.actions.githubusercontent.com"
  state_bucket_arn                  = "arn:aws:s3:::livento-123456789012-terraform-state"
  state_kms_key_arn                 = "arn:aws:kms:ap-southeast-1:123456789012:key/11111111-2222-4333-8444-555555555555"
  terraform_state_prefixes          = ["livento/production/"]
  deployment_policy_arns            = []
  permissions_boundary_arn          = null
}

run "production_identity_is_exactly_scoped" {
  command = plan

  assert {
    condition     = aws_iam_role.github_terraform.name == "livento-github-terraform-production"
    error_message = "Production role name must encode the protected environment."
  }

  assert {
    condition     = local.github_subject == "repo:livento-company@123456/livento@789012:environment:production"
    error_message = "Production trust subject must be exact."
  }

  assert {
    condition     = local.state_object_arns == ["arn:aws:s3:::livento-123456789012-terraform-state/livento/production/*"]
    error_message = "Production role must only address production state objects."
  }
}

run "staging_identity_is_exactly_scoped" {
  command = plan

  variables {
    github_environment       = "staging"
    terraform_state_prefixes = ["livento/staging/"]
  }

  assert {
    condition     = aws_iam_role.github_terraform.name == "livento-github-terraform-staging"
    error_message = "Staging role name must encode the protected environment."
  }

  assert {
    condition     = local.github_subject == "repo:livento-company@123456/livento@789012:environment:staging"
    error_message = "Staging trust subject must be exact."
  }

  assert {
    condition     = local.state_object_arns == ["arn:aws:s3:::livento-123456789012-terraform-state/livento/staging/*"]
    error_message = "Staging role must only address staging state objects."
  }
}

run "rejects_cross_environment_state_access" {
  command = plan

  variables {
    github_environment       = "staging"
    terraform_state_prefixes = ["livento/production/"]
  }

  expect_failures = [
    aws_iam_role.github_terraform,
  ]
}

run "rejects_deployment_policy_without_boundary" {
  command = plan

  variables {
    deployment_policy_arns   = ["arn:aws:iam::123456789012:policy/livento-staging-deploy"]
    permissions_boundary_arn = null
  }

  expect_failures = [
    aws_iam_role.github_terraform,
  ]
}
