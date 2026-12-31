terraform {
  required_version = ">= 1.17"
  required_providers {
    platform = {
      source  = "jfrog/platform"
      version = "2.2.11"
    }
    project = {
      source  = "jfrog/project"
      version = "1.9.9"
    }
  }
}

provider "platform" {
  url          = var.url
  access_token = var.access_token
}

provider "project" {
  url          = var.url
  access_token = var.access_token
}
