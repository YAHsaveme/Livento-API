data "aws_subnet" "selected" {
  id = var.subnet_id
}

data "aws_ssm_parameter" "al2023_arm64" {
  name = "/aws/service/ami-amazon-linux-latest/al2023-ami-kernel-default-arm64"
}

resource "aws_cloudwatch_log_group" "data" {
  name              = "/livento/${var.environment}/data-node"
  retention_in_days = var.log_retention_days
  kms_key_id        = var.kms_key_arn

  tags = var.tags
}

resource "aws_instance" "data" {
  ami                         = data.aws_ssm_parameter.al2023_arm64.value
  instance_type               = var.instance_type
  subnet_id                   = var.subnet_id
  vpc_security_group_ids      = [aws_security_group.data.id]
  associate_public_ip_address = true
  iam_instance_profile        = aws_iam_instance_profile.data.name
  monitoring                  = true

  user_data_replace_on_change = false
  user_data                   = <<-EOT
    #!/bin/bash
    set -euo pipefail
    command -v aws >/dev/null 2>&1 || dnf install -y awscli2
    install -d -m 0700 /opt/livento/bootstrap
    aws s3 cp --region ${var.aws_region} s3://${aws_s3_bucket.bootstrap.id}/${aws_s3_object.bootstrap.key} /opt/livento/bootstrap/secure-data-node.sh
    chmod 0700 /opt/livento/bootstrap/secure-data-node.sh
    /opt/livento/bootstrap/secure-data-node.sh \
      ${var.aws_region} \
      ${aws_ebs_volume.data.id} \
      ${var.parameter_prefix} \
      ${aws_cloudwatch_log_group.data.name} \
      '${var.redis_image}' \
      '${var.kafka_image}' \
      '${var.clickhouse_image}'
  EOT

  root_block_device {
    encrypted   = true
    kms_key_id  = var.kms_key_arn
    volume_size = 30
    volume_type = "gp3"

    tags = merge(var.tags, { DataClass = "replaceable-os" })
  }

  metadata_options {
    http_endpoint               = "enabled"
    http_protocol_ipv6          = "disabled"
    http_put_response_hop_limit = 1
    http_tokens                 = "required"
    instance_metadata_tags      = "enabled"
  }

  lifecycle {
    prevent_destroy = true

    precondition {
      condition = (
        length(setsubtract(toset(keys(var.parameter_names)), local.expected_parameter_keys)) == 0 &&
        length(setsubtract(local.expected_parameter_keys, toset(keys(var.parameter_names)))) == 0
      )
      error_message = "parameter_names must contain exactly the ten secure data-node parameter keys."
    }

    precondition {
      condition     = alltrue([for image in [var.redis_image, var.kafka_image, var.clickhouse_image] : can(regex("@sha256:[0-9a-f]{64}$", image))])
      error_message = "Every data-plane image must be pinned by sha256 digest."
    }
  }

  depends_on = [aws_s3_object.bootstrap]

  tags = merge(var.tags, {
    Name      = local.name
    Capacity  = "on-demand"
    ManagedBy = "terraform-and-ssm"
  })
}

resource "aws_cloudwatch_metric_alarm" "instance_status" {
  alarm_name          = "${local.name}-instance-status"
  alarm_description   = "Data node failed an EC2 instance status check."
  comparison_operator = "GreaterThanThreshold"
  evaluation_periods  = 2
  threshold           = 0
  metric_name         = "StatusCheckFailed_Instance"
  namespace           = "AWS/EC2"
  period              = 60
  statistic           = "Maximum"
  treat_missing_data  = "breaching"

  dimensions = { InstanceId = aws_instance.data.id }
  tags       = var.tags
}
