variable "url" {
  type        = string
  description = "Base URL of artifactweave, without /artifactory."
}

variable "access_token" {
  type        = string
  sensitive   = true
  description = "Admin access token, sent as a Bearer token."
}

variable "project_key" {
  type        = string
  default     = "tflc"
  description = "Key of the project, which is also the prefix of its stage's name and the import ID of its lifecycle."
}

variable "global_stage_name" {
  type        = string
  default     = "TFQA"
  description = "Name of the global stage the project's lifecycle lists in revision 1, which is also its import ID."
}

variable "spare_stage_name" {
  type        = string
  default     = "TFSPARE"
  description = "Name of the global stage that joins the project's lifecycle in revision 2, which is also its import ID."
}

variable "revision" {
  type        = number
  default     = 1
  description = "Revision 2 makes the spare stage a promote stage and lists it in place of the global one. Revision 3 leaves DEV alone in the project's lifecycle, which a destroy needs."
  validation {
    condition     = contains([1, 2, 3], var.revision)
    error_message = "Use revision 1, 2 or 3."
  }
}
