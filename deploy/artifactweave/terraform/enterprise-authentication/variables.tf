variable "url" {
  type        = string
  description = "Base URL of artifactweave, without /artifactory."
}

variable "access_token" {
  type        = string
  sensitive   = true
  description = "Admin access token, sent as a Bearer token."
}

variable "saml_certificate" {
  type        = string
  sensitive   = true
  default     = null
  description = "PEM certificate of the SAML identity provider."
}

variable "oauth_client_secret" {
  type        = string
  sensitive   = true
  default     = null
  description = "Client secret of the OAuth provider tf-github, write-only on the server."
}

variable "crowd_password" {
  type        = string
  sensitive   = true
  default     = null
  description = "Application password of the Crowd integration, write-only on the server."
}

variable "update" {
  type        = bool
  default     = false
  description = "Change one non-secret field of each resource: the SAML login URL, the OAuth provider's auth URL, the Crowd session validation interval and HTTP SSO profile access."
}
