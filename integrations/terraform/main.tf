terraform {
  required_providers {
    external = {
      source = "hashicorp/external"
    }
  }
}

variable "access_points" {
  description = "One management endpoint per access point"
  type        = map(string)
}

data "external" "wlans" {
  for_each = var.access_points
  program  = ["python3", "${path.module}/read_wifi.py"]

  query = {
    host      = each.value
    operation = "wlans"
  }
}

output "wlans" {
  value = { for key, value in data.external.wlans : key => jsondecode(value.result.data) }
}
