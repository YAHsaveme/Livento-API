resource "aws_service_discovery_http_namespace" "connect" {
  count = var.deploy_services ? 1 : 0

  name        = "${var.project_name}-${var.environment}"
  description = "Livento ECS Service Connect namespace"
  tags        = var.tags
}

resource "aws_ecs_service" "otel" {
  count = var.deploy_services ? 1 : 0

  name                    = "${var.project_name}-${var.environment}-otel-collector"
  cluster                 = var.cluster_arn
  task_definition         = aws_ecs_task_definition.otel[0].arn
  scheduling_strategy     = "DAEMON"
  launch_type             = "EC2"
  enable_ecs_managed_tags = true
  propagate_tags          = "SERVICE"

  deployment_minimum_healthy_percent = 0
  deployment_maximum_percent         = 100

  tags = var.tags
}

resource "aws_ecs_service" "service" {
  for_each = local.deployed_definitions

  name            = each.key
  cluster         = var.cluster_arn
  task_definition = aws_ecs_task_definition.service[each.key].arn
  desired_count   = 1

  enable_ecs_managed_tags = true
  enable_execute_command  = true
  propagate_tags          = "SERVICE"

  capacity_provider_strategy {
    capacity_provider = var.capacity_provider_name
    base              = 1
    weight            = 1
  }

  deployment_circuit_breaker {
    enable   = true
    rollback = true
  }

  deployment_minimum_healthy_percent = 50
  deployment_maximum_percent         = 200
  health_check_grace_period_seconds  = contains(keys(local.service_definitions), each.key) ? 60 : null

  dynamic "load_balancer" {
    for_each = contains(keys(local.service_definitions), each.key) ? [1] : []
    content {
      target_group_arn = aws_lb_target_group.service[each.key].arn
      container_name   = each.key
      container_port   = local.service_definitions[each.key].port
    }
  }

  dynamic "service_connect_configuration" {
    for_each = contains(keys(local.service_definitions), each.key) && local.service_definitions[each.key].connect ? [1] : []
    content {
      enabled   = true
      namespace = aws_service_discovery_http_namespace.connect[0].arn

      log_configuration {
        log_driver = "awslogs"
        options = {
          awslogs-group         = aws_cloudwatch_log_group.service[each.key].name
          awslogs-region        = var.aws_region
          awslogs-stream-prefix = "service-connect"
        }
      }

      service {
        port_name      = "${each.key}-http"
        discovery_name = each.key

        client_alias {
          dns_name = each.key
          port     = local.service_definitions[each.key].port
        }
      }
    }
  }

  ordered_placement_strategy {
    type  = "binpack"
    field = "memory"
  }

  ordered_placement_strategy {
    type  = "spread"
    field = "attribute:ecs.availability-zone"
  }

  depends_on = [
    aws_ecs_service.otel,
    aws_lb_listener_rule.service,
  ]

  tags = merge(var.tags, { Service = each.key })
}

resource "aws_appautoscaling_target" "service" {
  for_each = local.deployed_definitions

  min_capacity       = 1
  max_capacity       = each.value.max_count
  resource_id        = "service/${var.cluster_name}/${aws_ecs_service.service[each.key].name}"
  scalable_dimension = "ecs:service:DesiredCount"
  service_namespace  = "ecs"
}

resource "aws_appautoscaling_policy" "cpu" {
  for_each = local.deployed_definitions

  name               = "${each.key}-cpu"
  policy_type        = "TargetTrackingScaling"
  resource_id        = aws_appautoscaling_target.service[each.key].resource_id
  scalable_dimension = aws_appautoscaling_target.service[each.key].scalable_dimension
  service_namespace  = aws_appautoscaling_target.service[each.key].service_namespace

  target_tracking_scaling_policy_configuration {
    target_value       = 65
    scale_in_cooldown  = 300
    scale_out_cooldown = 60

    predefined_metric_specification {
      predefined_metric_type = "ECSServiceAverageCPUUtilization"
    }
  }
}

resource "aws_appautoscaling_policy" "memory" {
  for_each = local.deployed_definitions

  name               = "${each.key}-memory"
  policy_type        = "TargetTrackingScaling"
  resource_id        = aws_appautoscaling_target.service[each.key].resource_id
  scalable_dimension = aws_appautoscaling_target.service[each.key].scalable_dimension
  service_namespace  = aws_appautoscaling_target.service[each.key].service_namespace

  target_tracking_scaling_policy_configuration {
    target_value       = 75
    scale_in_cooldown  = 300
    scale_out_cooldown = 60

    predefined_metric_specification {
      predefined_metric_type = "ECSServiceAverageMemoryUtilization"
    }
  }
}
