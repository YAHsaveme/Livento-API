resource "aws_db_subnet_group" "this" {
  name       = "${local.name}-database"
  subnet_ids = aws_subnet.database[*].id

  tags = merge(var.tags, { Name = "${local.name}-database" })
}

resource "aws_db_instance" "postgres" {
  identifier = "${local.name}-postgres"

  engine             = "postgres"
  engine_version     = var.database_engine_version
  instance_class     = var.database_instance_class
  ca_cert_identifier = var.database_ca_cert_identifier

  db_name  = "livento"
  username = "livento_admin"

  manage_master_user_password   = true
  master_user_secret_kms_key_id = aws_kms_key.platform.arn

  allocated_storage     = 50
  max_allocated_storage = 200
  storage_type          = "gp3"
  storage_encrypted     = true
  kms_key_id            = aws_kms_key.platform.arn

  db_subnet_group_name   = aws_db_subnet_group.this.name
  vpc_security_group_ids = [aws_security_group.database.id]
  publicly_accessible    = false
  multi_az               = var.database_multi_az

  backup_retention_period = 7
  backup_window           = "17:00-18:00"
  maintenance_window      = "sun:18:30-sun:19:30"
  copy_tags_to_snapshot   = true

  auto_minor_version_upgrade          = true
  iam_database_authentication_enabled = true
  deletion_protection                 = true
  skip_final_snapshot                 = false
  final_snapshot_identifier           = var.database_final_snapshot_identifier
  apply_immediately                   = false

  lifecycle {
    prevent_destroy = true
  }

  tags = merge(var.tags, {
    Name      = "${local.name}-postgres"
    DataClass = "customer-operational-data"
  })
}
