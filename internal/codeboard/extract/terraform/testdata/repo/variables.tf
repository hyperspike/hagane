variable "region" {
  description = "Where the shop runs."
  type        = string
  default     = "us-east-1"
}

// Prefix for every name.
variable "prefix" {
  type = string
}

variable "cidr" {}

variable "instances" {
  type = number
}

variable "disks" {
  type = list(object({
    size = number
  }))
  validation {
    condition     = length(var.disks) < 4
    error_message = "Too many disks."
  }
}
