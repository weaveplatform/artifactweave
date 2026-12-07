variable "url" {
  type        = string
  description = "Base URL of artifactweave, without /artifactory, for example https://artifacts.example.com."
}

variable "access_token" {
  type        = string
  sensitive   = true
  description = "Admin access token, sent as a Bearer token."
}

variable "resource_prefix" {
  type        = string
  default     = "tfp17"
  description = "Short prefix of the worker keys and of the repository key the download gate filters on."
  validation {
    condition     = can(regex("^[a-z][a-z0-9-]{1,9}$", var.resource_prefix))
    error_message = "Use 2 to 10 lowercase letters, digits or hyphens, starting with a letter."
  }
}

variable "revision" {
  type        = number
  default     = 1
  description = "Revision 2 changes the download gate's description, source, secrets and filter, and the nightly worker's timezone."
  validation {
    condition     = contains([1, 2], var.revision)
    error_message = "Use revision 1 or 2."
  }
}

variable "secret_value" {
  type        = string
  sensitive   = true
  description = "Value of the download gate's gate_token secret; revision 1 also derives its gate_salt secret from it."
}
