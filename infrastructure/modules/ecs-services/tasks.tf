resource "aws_cloudwatch_log_group" "service" {
  for_each = local.deployed_definitions

  name              = "/livento/${var.environment}/${each.key}"
  retention_in_days = var.log_retention_days
  kms_key_id        = var.kms_key_arn

  tags = var.tags
}

resource "aws_ecs_task_definition" "service" {
  for_each = local.deployed_definitions

  family                   = "${var.project_name}-${var.environment}-${each.key}"
  network_mode             = "bridge"
  requires_compatibilities = ["EC2"]
  execution_role_arn       = module.roles[each.key].execution_role_arn
  task_role_arn            = module.roles[each.key].task_role_arn

  runtime_platform {
    cpu_architecture        = "ARM64"
    operating_system_family = "LINUX"
  }

  volume {
    name = "tmp"
  }

  container_definitions = jsonencode([
    merge({
      name                   = each.key
      image                  = var.image_refs[each.key]
      essential              = true
      cpu                    = each.value.cpu
      memoryReservation      = each.value.memory
      memory                 = each.value.memory * 2
      readonlyRootFilesystem = true
      user                   = "65532"
      stopTimeout            = 30
      environment            = local.app_environments[each.key]
      secrets                = local.app_secrets[each.key]
      mountPoints            = [{ sourceVolume = "tmp", containerPath = "/tmp", readOnly = false }]
      linuxParameters        = { initProcessEnabled = true }
      logConfiguration = {
        logDriver = "awslogs"
        options = {
          awslogs-group         = aws_cloudwatch_log_group.service[each.key].name
          awslogs-region        = var.aws_region
          awslogs-stream-prefix = "ecs"
        }
      }
      portMappings = contains(keys(local.service_definitions), each.key) ? [{
        name          = "${each.key}-http"
        containerPort = local.service_definitions[each.key].port
        hostPort      = 0
        protocol      = "tcp"
        appProtocol   = "http"
      }] : []
      healthCheck = contains(keys(local.service_definitions), each.key) ? {
        command     = ["CMD-SHELL", "curl -fsS http://127.0.0.1:${local.service_definitions[each.key].port}/healthz || exit 1"]
        interval    = 30
        timeout     = 5
        retries     = 3
        startPeriod = 30
      } : null
      }, var.registry_credentials_secret_arn == null ? {} : {
      repositoryCredentials = { credentialsParameter = var.registry_credentials_secret_arn }
    })
  ])

  tags = var.tags

  lifecycle {
    precondition {
      condition = (
        length(setsubtract(toset(keys(var.image_refs)), local.expected_services)) == 0 &&
        length(setsubtract(local.expected_services, toset(keys(var.image_refs)))) == 0
      )
      error_message = "image_refs must contain exactly the 13 Livento runtime processes."
    }

    precondition {
      condition     = alltrue([for image in values(var.image_refs) : can(regex("@sha256:[0-9a-f]{64}$", image))])
      error_message = "Every image_refs value must be pinned by sha256 digest."
    }
  }
}

resource "aws_cloudwatch_log_group" "otel" {
  count = var.deploy_services ? 1 : 0

  name              = "/livento/${var.environment}/otel-collector"
  retention_in_days = var.log_retention_days
  kms_key_id        = var.kms_key_arn

  tags = var.tags
}

resource "aws_ecs_task_definition" "otel" {
  count = var.deploy_services ? 1 : 0

  family                   = "${var.project_name}-${var.environment}-otel-collector"
  network_mode             = "host"
  requires_compatibilities = ["EC2"]
  execution_role_arn       = module.otel_role[0].execution_role_arn
  task_role_arn            = module.otel_role[0].task_role_arn

  runtime_platform {
    cpu_architecture        = "ARM64"
    operating_system_family = "LINUX"
  }

  container_definitions = jsonencode([{
    name                   = "otel-collector"
    image                  = var.otel_collector_image
    essential              = true
    cpu                    = 128
    memoryReservation      = 256
    memory                 = 512
    readonlyRootFilesystem = true
    stopTimeout            = 30
    environment = [
      { name = "AWS_REGION", value = var.aws_region },
      { name = "AWS_STS_REGIONAL_ENDPOINTS", value = "regional" },
      { name = "GOMEMLIMIT", value = "192MiB" },
    ]
    secrets = [{ name = "AOT_CONFIG_CONTENT", valueFrom = var.otel_config_parameter_arn }]
    portMappings = [{
      name          = "otlp-http"
      containerPort = 4318
      hostPort      = 4318
      protocol      = "tcp"
    }]
    linuxParameters = { initProcessEnabled = true }
    logConfiguration = {
      logDriver = "awslogs"
      options = {
        awslogs-group         = aws_cloudwatch_log_group.otel[0].name
        awslogs-region        = var.aws_region
        awslogs-stream-prefix = "ecs"
      }
    }
  }])

  tags = var.tags
}
