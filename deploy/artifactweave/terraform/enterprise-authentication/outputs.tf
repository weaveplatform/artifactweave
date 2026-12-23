output "saml_name" {
  value       = platform_saml_settings.this.name
  description = "Name of the SAML setting, which is also its import ID."
}

output "crowd_server_url" {
  value       = platform_crowd_settings.this.server_url
  description = "Crowd server URL, which is the Crowd import ID."
}

output "http_sso_remote_user_request_variable" {
  value       = platform_http_sso_settings.this.remote_user_request_variable
  description = "HTTP SSO request variable, which is the HTTP SSO import ID."
}
