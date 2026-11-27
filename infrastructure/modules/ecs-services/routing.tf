resource "aws_lb_target_group" "service" {
  for_each = local.deployed_http

  name = var.environment == "production" ? (
    substr("${var.project_name}-${replace(each.key, "-service", "")}", 0, 32)
    ) : (
    substr("${var.project_name}-${var.environment}-${replace(each.key, "-service", "")}", 0, 32)
  )
  port                 = each.value.port
  protocol             = "HTTP"
  target_type          = "instance"
  vpc_id               = var.vpc_id
  deregistration_delay = 30

  health_check {
    enabled             = true
    healthy_threshold   = 2
    unhealthy_threshold = 3
    interval            = 30
    timeout             = 5
    path                = "/healthz"
    protocol            = "HTTP"
    matcher             = "200"
  }

  tags = merge(var.tags, { Service = each.key })
}

resource "aws_lb_listener_rule" "service" {
  for_each = { for route, definition in local.routes : route => definition if var.deploy_services }

  listener_arn = var.https_listener_arn
  priority     = each.value.priority

  action {
    type             = "forward"
    target_group_arn = aws_lb_target_group.service[each.value.service].arn
  }

  condition {
    path_pattern {
      regex_values = each.value.regex_values
    }
  }

  condition {
    http_header {
      http_header_name = "X-Livento-Origin-Verify"
      values           = [var.cloudflare_origin_verify_token]
    }
  }

  dynamic "transform" {
    for_each = each.value.rewrite_regex == null ? [] : [1]
    content {
      type = "url-rewrite"

      url_rewrite_config {
        rewrite {
          regex   = each.value.rewrite_regex
          replace = each.value.rewrite_replace
        }
      }
    }
  }

  tags = merge(var.tags, { Route = each.key })
}

resource "aws_lb_listener_rule" "health" {
  count = var.deploy_services ? 1 : 0

  listener_arn = var.https_listener_arn
  priority     = 10

  action {
    type = "fixed-response"

    fixed_response {
      content_type = "application/json"
      message_body = jsonencode({ status = "ok" })
      status_code  = "200"
    }
  }

  condition {
    path_pattern {
      values = ["/healthz"]
    }
  }

  condition {
    http_header {
      http_header_name = "X-Livento-Origin-Verify"
      values           = [var.cloudflare_origin_verify_token]
    }
  }

  tags = var.tags
}
