terraform {
  required_providers {
    aws = { source = "hashicorp/aws" }
  }
}

provider "aws" {
  region = var.region
}

provider "aws" {
  alias  = "west"
  region = "us-west-2"
}

locals {
  # The common name prefix.
  name = "${var.prefix}-shop"
  tags = { Name = local.name }
}

# Access logs for the shop.
# Kept for ninety days.
resource "aws_s3_bucket" "logs" {
  provider = aws.west
  bucket   = local.name # trailing comments are not summaries
  tags     = local.tags
}

data "aws_ami" "base" {
  most_recent = true
}

/*
 * The web server.
 */
resource "aws_instance" "web" {
  count         = var.instances
  ami           = data.aws_ami.base.id
  subnet_id     = module.vpc.subnet_ids[count.index]
  password_hint = "s3cr3t"

  dynamic "ebs_block_device" {
    for_each = var.disks
    content {
      volume_size = ebs_block_device.value.size
    }
  }

  provisioner "local-exec" {
    command = "echo ${self.public_ip} ${path.module}"
  }

  lifecycle {
    ignore_changes       = [aws_s3_bucket.logs]
    replace_triggered_by = [aws_s3_bucket.logs.id]
  }

  depends_on = [aws_s3_bucket.logs]
}

module "vpc" {
  source      = "./modules/vpc"
  description = "Not a description: modules have no such argument, but it is kept."
  cidr        = var.cidr
  providers = {
    aws = aws.west
  }
}

module "consul" {
  source = "hashicorp/consul/aws"
}

module "private" {
  source = "git::https://user:token@example.com/m.git"
}

output "vpc_id" {
  description = "The VPC's ID."
  value       = module.vpc.vpc_id
}

output "sizes" {
  value = [for d in var.disks : d.size if d.size > local.min]
}
