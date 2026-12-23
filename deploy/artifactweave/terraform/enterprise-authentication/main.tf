# The four enterprise authentication settings, all left disabled. The
# scenario qualifies each resource's lifecycle (apply, plan, import and
# destroy), not sign-in: a provider is enabled only by the tests of its own
# sign-in path, and Crowd and HTTP SSO cannot be enabled without a reachable
# Crowd server or a trusted reverse proxy.
#
# Set update to change one non-secret field of each resource, as a second
# apply does.

resource "platform_saml_settings" "this" {
  name                  = "Default"
  enable                = false
  login_url             = var.update ? "https://idp.example.invalid/sso/v2" : "https://idp.example.invalid/sso"
  logout_url            = "https://idp.example.invalid/slo"
  certificate           = var.saml_certificate
  service_provider_name = "https://artifactweave.example.invalid/saml/sp"
}

# Reading the settings back clears the resource's ID when no provider is
# configured, so one provider is required even though the integration is off.
resource "artifactory_oauth_settings" "this" {
  enable = false

  oauth_provider {
    name          = "tf-github"
    type          = "github"
    client_id     = "tf-github-client"
    client_secret = var.oauth_client_secret
    api_url       = "https://github.example.invalid/api/v3/user"
    auth_url      = var.update ? "https://github.example.invalid/login/oauth/authorize/v2" : "https://github.example.invalid/login/oauth/authorize"
    token_url     = "https://github.example.invalid/login/oauth/access_token"
  }
}

resource "platform_crowd_settings" "this" {
  enable                      = false
  server_url                  = "https://crowd.example.invalid/crowd"
  application_name            = "tf-crowd"
  password                    = var.crowd_password
  session_validation_interval = var.update ? 5 : 0
}

resource "platform_http_sso_settings" "this" {
  proxied                      = false
  remote_user_request_variable = "REMOTE_USER"
  allow_user_to_access_profile = var.update
}
