variable "url" {
  type        = string
  description = "ArtifactWeave base URL without /artifactory."
}

variable "access_token" {
  type        = string
  sensitive   = true
  description = "Administrator token for this isolated provider fixture."
}

variable "policy_key" {
  type        = string
  default     = "tf-p16-archive-policy"
  description = "Key of the global smart archive policy."
}

variable "repository_key" {
  type        = string
  default     = "tf-p16-archive-maven"
  description = "Name of the Maven repository selected in the default project."
}
