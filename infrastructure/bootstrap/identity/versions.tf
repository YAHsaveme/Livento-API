terraform {
  required_version = ">= 1.10.0, < 2.0.0"

  backend "s3" {
    encrypt      = true
    use_lockfile = true
  }

  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = ">= 6.0.0, < 7.0.0"
    }
  }
}

provider "aws" {
  region = var.aws_region

  default_tags {
    tags = merge(var.tags, {
      Environment = var.github_environment
      ManagedBy   = "terraform"
      Project     = var.project_name
    })
  }
}
