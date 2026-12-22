resource "helm_release" "app" {
  name   = "app"
  chart  = "./charts/app"
  values = [templatefile("templates/values.tpl", { n = local.name })]
}

resource "helm_release" "remote" {
  name       = "nginx"
  repository = "https://charts.example.com"
  chart      = "nginx"
}

resource "null_resource" "init" {
  triggers = {
    script  = filesha256("${path.module}/scripts/init.sh")
    dynamic = file(var.prefix)
    all     = fileset(path.module, "scripts/*.sh")
    missing = file("${path.module}/scripts/none.sh")
    outside = file("../../etc/passwd")
  }
}
