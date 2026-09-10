output "private_dns_name" {
  value = "data.livento.internal"
}

output "instance_id" {
  value = aws_instance.data.id
}

output "data_volume_id" {
  value = aws_ebs_volume.data.id
}

output "security_group_id" {
  value = aws_security_group.data.id
}
