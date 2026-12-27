variable "url" {
  type        = string
  description = "Base URL of artifactweave, without /artifactory."
}

variable "access_token" {
  type        = string
  sensitive   = true
  description = "Admin access token, sent as a Bearer token."
}

variable "user_name" {
  type        = string
  default     = "tf-scim-alice"
  description = "User name of the first SCIM user, which is also its import ID."
}

variable "second_user_name" {
  type        = string
  default     = "tf-scim-bob"
  description = "User name of the second SCIM user, which is also its import ID."
}

variable "group_name" {
  type        = string
  default     = "tf-scim-developers"
  description = "Name of the SCIM group, which is also its id and its import ID."
}

variable "email_domain" {
  type        = string
  default     = "example.test"
  description = "Domain of the users' e-mail addresses."
}

variable "update" {
  type        = bool
  default     = false
  description = "Change the first user's e-mail address, deactivate the second user and reduce the group to the first user, as a second apply."
}
