locals {
  name = "${var.project_name}-${var.environment}-data"
  expected_parameter_keys = toset([
    "clickhouse_password",
    "clickhouse_user",
    "kafka_cluster_id",
    "kafka_keystore_password",
    "kafka_sasl_password",
    "kafka_sasl_username",
    "redis_password",
    "tls_ca_pem",
    "tls_cert_pem",
    "tls_key_pem",
  ])
  parameter_arns = toset([
    for name in values(var.parameter_names) : "arn:${data.aws_partition.current.partition}:ssm:${var.aws_region}:${data.aws_caller_identity.current.account_id}:parameter/${trimprefix(name, "/")}"
  ])
}
