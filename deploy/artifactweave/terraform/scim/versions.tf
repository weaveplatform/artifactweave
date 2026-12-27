terraform {
  required_version = ">= 1.17"
  required_providers {
    platform = {
      source  = "jfrog/platform"
      version = "2.2.11"
    }
  }
}

provider "platform" {
  url          = var.url
  access_token = var.access_token
}
