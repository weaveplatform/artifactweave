variable "url" {
  type        = string
  description = "Base URL of artifactweave, without /artifactory."
}
variable "access_token" {
  type        = string
  sensitive   = true
  description = "Admin access token, sent as a Bearer token."
}
variable "alias_prefix" {
  type        = string
  default     = "tf-distribution"
  description = "Prefix of the two trusted keys' aliases, which must be unique on the instance."
}
variable "public_key" {
  type        = string
  description = "ASCII-armored OpenPGP public key to trust, stored under the alias alias_prefix-plain."
}
variable "indented_public_key" {
  type        = string
  description = "A second ASCII-armored OpenPGP public key, stored under the alias alias_prefix-indented after every line is indented with a tab, as a heredoc inside a block often leaves it."
}
