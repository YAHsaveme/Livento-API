resource "aws_security_group" "data" {
  name        = local.name
  description = "Private Redis, Kafka and ClickHouse data plane; no public ingress"
  vpc_id      = var.vpc_id
  egress      = []

  tags = merge(var.tags, { Name = local.name })
}

resource "aws_vpc_security_group_ingress_rule" "redis" {
  security_group_id            = aws_security_group.data.id
  referenced_security_group_id = var.app_security_group_id
  from_port                    = 6379
  to_port                      = 6379
  ip_protocol                  = "tcp"
  description                  = "Redis TLS from ECS apps"
}

resource "aws_vpc_security_group_ingress_rule" "kafka" {
  security_group_id            = aws_security_group.data.id
  referenced_security_group_id = var.app_security_group_id
  from_port                    = 9094
  to_port                      = 9094
  ip_protocol                  = "tcp"
  description                  = "Kafka SASL TLS from ECS apps"
}

resource "aws_vpc_security_group_ingress_rule" "clickhouse" {
  security_group_id            = aws_security_group.data.id
  referenced_security_group_id = var.app_security_group_id
  from_port                    = 9440
  to_port                      = 9440
  ip_protocol                  = "tcp"
  description                  = "ClickHouse native TLS from ECS apps"
}

resource "aws_vpc_security_group_egress_rule" "https" {
  security_group_id = aws_security_group.data.id
  cidr_ipv4         = "0.0.0.0/0"
  from_port         = 443
  to_port           = 443
  ip_protocol       = "tcp"
  description       = "AWS APIs and pinned public container registries"
}

resource "aws_vpc_security_group_egress_rule" "dns_udp" {
  security_group_id = aws_security_group.data.id
  cidr_ipv4         = var.vpc_cidr
  from_port         = 53
  to_port           = 53
  ip_protocol       = "udp"
  description       = "VPC DNS"
}

resource "aws_vpc_security_group_egress_rule" "dns_tcp" {
  security_group_id = aws_security_group.data.id
  cidr_ipv4         = var.vpc_cidr
  from_port         = 53
  to_port           = 53
  ip_protocol       = "tcp"
  description       = "VPC DNS fallback"
}

resource "aws_vpc_security_group_egress_rule" "app_to_redis" {
  security_group_id            = var.app_security_group_id
  referenced_security_group_id = aws_security_group.data.id
  from_port                    = 6379
  to_port                      = 6379
  ip_protocol                  = "tcp"
  description                  = "ECS apps to Redis TLS"
}

resource "aws_vpc_security_group_egress_rule" "app_to_kafka" {
  security_group_id            = var.app_security_group_id
  referenced_security_group_id = aws_security_group.data.id
  from_port                    = 9094
  to_port                      = 9094
  ip_protocol                  = "tcp"
  description                  = "ECS apps to Kafka SASL TLS"
}

resource "aws_vpc_security_group_egress_rule" "app_to_clickhouse" {
  security_group_id            = var.app_security_group_id
  referenced_security_group_id = aws_security_group.data.id
  from_port                    = 9440
  to_port                      = 9440
  ip_protocol                  = "tcp"
  description                  = "ECS apps to ClickHouse TLS"
}

resource "aws_service_discovery_private_dns_namespace" "this" {
  name        = "livento.internal"
  description = "Private production data-plane discovery"
  vpc         = var.vpc_id

  tags = var.tags
}

resource "aws_service_discovery_service" "data" {
  name = "data"

  dns_config {
    namespace_id = aws_service_discovery_private_dns_namespace.this.id

    dns_records {
      ttl  = 30
      type = "A"
    }

    routing_policy = "MULTIVALUE"
  }

  health_check_custom_config {}

  tags = var.tags
}

resource "aws_service_discovery_instance" "data" {
  instance_id = aws_instance.data.id
  service_id  = aws_service_discovery_service.data.id

  attributes = {
    AWS_INSTANCE_IPV4 = aws_instance.data.private_ip
  }
}
