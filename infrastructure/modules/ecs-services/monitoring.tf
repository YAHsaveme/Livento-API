locals {
  alarm_actions = var.alarm_topic_arn == null ? [] : [var.alarm_topic_arn]
}

resource "aws_cloudwatch_metric_alarm" "service_running_tasks" {
  for_each = local.deployed_definitions

  alarm_name          = "${var.project_name}-${var.environment}-${each.key}-running-tasks"
  alarm_description   = "${each.key} had no running ECS task for three consecutive minutes."
  comparison_operator = "LessThanThreshold"
  evaluation_periods  = 3
  datapoints_to_alarm = 3
  threshold           = 1
  metric_name         = "RunningTaskCount"
  namespace           = "ECS/ContainerInsights"
  period              = 60
  statistic           = "Average"
  treat_missing_data  = "breaching"
  alarm_actions       = local.alarm_actions
  ok_actions          = local.alarm_actions

  dimensions = {
    ClusterName = var.cluster_name
    ServiceName = aws_ecs_service.service[each.key].name
  }

  tags = merge(var.tags, { Service = each.key })
}

resource "aws_cloudwatch_metric_alarm" "service_cpu" {
  for_each = local.deployed_definitions

  alarm_name          = "${var.project_name}-${var.environment}-${each.key}-cpu"
  alarm_description   = "${each.key} CPU utilization exceeded 90 percent for five minutes after autoscaling should have reacted."
  comparison_operator = "GreaterThanThreshold"
  evaluation_periods  = 5
  datapoints_to_alarm = 5
  threshold           = 90
  metric_name         = "CPUUtilization"
  namespace           = "AWS/ECS"
  period              = 60
  statistic           = "Average"
  treat_missing_data  = "notBreaching"
  alarm_actions       = local.alarm_actions
  ok_actions          = local.alarm_actions

  dimensions = {
    ClusterName = var.cluster_name
    ServiceName = aws_ecs_service.service[each.key].name
  }

  tags = merge(var.tags, { Service = each.key })
}

resource "aws_cloudwatch_metric_alarm" "service_memory" {
  for_each = local.deployed_definitions

  alarm_name          = "${var.project_name}-${var.environment}-${each.key}-memory"
  alarm_description   = "${each.key} memory utilization exceeded 90 percent for five minutes after autoscaling should have reacted."
  comparison_operator = "GreaterThanThreshold"
  evaluation_periods  = 5
  datapoints_to_alarm = 5
  threshold           = 90
  metric_name         = "MemoryUtilization"
  namespace           = "AWS/ECS"
  period              = 60
  statistic           = "Average"
  treat_missing_data  = "notBreaching"
  alarm_actions       = local.alarm_actions
  ok_actions          = local.alarm_actions

  dimensions = {
    ClusterName = var.cluster_name
    ServiceName = aws_ecs_service.service[each.key].name
  }

  tags = merge(var.tags, { Service = each.key })
}

resource "aws_cloudwatch_dashboard" "services" {
  count = var.deploy_services ? 1 : 0

  dashboard_name = "${var.project_name}-${var.environment}-services"
  dashboard_body = jsonencode({
    widgets = [
      {
        type   = "metric"
        x      = 0
        y      = 0
        width  = 24
        height = 8
        properties = {
          title  = "ECS service CPU and memory utilization"
          view   = "timeSeries"
          region = var.aws_region
          period = 60
          metrics = flatten([
            for service in sort(keys(local.deployed_definitions)) : [
              ["AWS/ECS", "CPUUtilization", "ClusterName", var.cluster_name, "ServiceName", service, { label = "${service} CPU" }],
              ["AWS/ECS", "MemoryUtilization", "ClusterName", var.cluster_name, "ServiceName", service, { label = "${service} memory" }],
            ]
          ])
        }
      },
      {
        type   = "metric"
        x      = 0
        y      = 8
        width  = 24
        height = 8
        properties = {
          title  = "ECS running tasks"
          view   = "timeSeries"
          region = var.aws_region
          period = 60
          metrics = [
            for service in sort(keys(local.deployed_definitions)) :
            ["ECS/ContainerInsights", "RunningTaskCount", "ClusterName", var.cluster_name, "ServiceName", service, { label = service }]
          ]
        }
      },
    ]
  })
}
