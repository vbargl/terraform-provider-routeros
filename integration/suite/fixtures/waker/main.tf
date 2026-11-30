# KnockerUp's RouterOS waker: a REST account and the www-ssl service.
resource "routeros_user_group" "waker" {
  provider = routeros.policy
  name     = "suite-waker"
  policy   = ["read,rest-api", "read,write,rest-api", "read"][local.step]
  comment  = ["created", "updated", "outside"][local.step]
}

resource "routeros_user" "waker" {
  provider            = routeros.policy
  name                = "suite-waker"
  group               = routeros_user_group.waker.name
  address             = ["172.23.0.0/16", "172.23.0.0/16,10.0.0.0/8", "10.0.0.0/8"][local.step]
  password_wo         = ["suite-waker-pass-1", "suite-waker-pass-2", "suite-waker-pass-3"][local.step]
  password_wo_version = tostring(local.step + 1)
}

resource "routeros_certificate" "waker" {
  name             = "suite-waker"
  common_name      = "router.suite.test"
  subject_alt_name = "DNS:router.suite.test,IP:127.0.0.1"
  days_valid       = "30"
}

resource "routeros_ip_service" "www_ssl" {
  name           = "www-ssl"
  port           = ["8443", "8444", "9443"][local.step]
  available_from = ["172.23.0.0/16", "172.23.0.0/16,10.0.0.0/8", "10.0.0.0/8"][local.step]
  certificate    = routeros_certificate.waker.name
  disabled       = "no"
}
