resource "aws_instance" "bastion" {
  user_data = file("${path.root}/scripts/init.sh")
  ami       = file("${path.module}/../../charts/app/Chart.yaml")
}
