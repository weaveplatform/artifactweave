# Reverse proxy

Status: routing guidance for the implemented protocols. P12 (#1826) stores the
descriptor's `urlBase` and the reverse proxy settings and renders the nginx snippet from
them.

artifactweave serves every JFrog path on one listener: `/artifactory/...`, `/access/...`,
`/event/...`, `/router/api/v1/system/health`, `/.well-known/terraform.json` and
`/v2/...`. A reverse proxy in front of it only needs to forward everything and terminate
TLS.

## Base URL

Responses that embed absolute URLs (npm tarballs, Helm chart URLs, NuGet service index,
Terraform download URLs, Docker upload locations and the token realm, file info `uri`)
use this precedence, matching Artifactory:

1. `X-JFrog-Override-Base-Url` request header
2. a stored `urlBase` (descriptor PATCH, `config apply`, the bootstrap descriptor or
   `PUT /artifactory/api/system/configuration/baseUrl`), else `base_url` from the
   application configuration
3. `X-Forwarded-Proto`, `X-Forwarded-Host`, `X-Forwarded-Port`
4. The request's own scheme and host

**Set `base_url` in production.** It is the public URL clients reach artifactweave at, and once
it is set no request header except `X-JFrog-Override-Base-Url` changes the URLs artifactweave
hands out. Without it, artifactweave builds them from the forwarded headers, and failing those
from the request; a client whose proxy passes on its own `X-Forwarded-Host` and
`X-Forwarded-Proto` then chooses those
URLs, the Docker token realm among them. Have the proxy set or overwrite the `X-Forwarded-*`
headers rather than pass on what the client sent, and strip `X-JFrog-Override-Base-Url` from
client requests unless the proxy sets it itself: artifactweave, like Artifactory, honours it on
every request. The legacy `X-Artifactory-Override-Base-Url` is ignored; use
`X-JFrog-Override-Base-Url`. Behind a chain of proxies, such as a load balancer in front of an
ingress, each header can arrive as a comma-separated list, one entry per proxy. artifactweave
uses each header's first entry, the client-facing one, so the outermost proxy must set the
headers and inner proxies must append to them or pass them through, never replace them.

A header that does not give a usable URL is skipped, and the next source in the list decides,
as in Artifactory:

- `X-JFrog-Override-Base-Url` must be an `http` or `https` URL with a host and without user
  information, a query or a fragment.
- `X-Forwarded-Host` counts only together with an `X-Forwarded-Proto` of `http` or `https`. A
  proxy that sends only the host must send both; otherwise the URLs name the request's own
  host.

## HTTP SSO

With HTTP SSO, a reverse proxy that has authenticated the user names them in a request header,
and artifactweave signs that user in without a password. The proxy is trusted by the TCP peer
address of its connection to artifactweave, never by anything in the request.

1. Set `http_sso.trusted_proxies` to the proxy's address or prefix, where `listen` is set (file,
   `ARTIFACTWEAVE_HTTP_SSO_TRUSTED_PROXIES` or `--http_sso.trusted_proxies`). It is an
   application setting, not an API or descriptor field, and it is read at start-up.
2. Enable HTTP SSO with `PUT /access/api/v1/httpsso` `{"http_sso_proxied": true}` or the
   descriptor's `security.httpSsoSettings.httpSsoProxied: true`. While the trust list is empty
   both answer 400, `http_sso_proxied: HTTP SSO needs http_sso.trusted_proxies`.

What artifactweave does with the header:

- It reads `remote_user_request_variable` (default `REMOTE_USER`) only from a request whose
  peer is in the trust list, and only while HTTP SSO is enabled. `X-Forwarded-For`,
  `Forwarded` and `X-Real-IP` never decide the peer.
- It removes the header, and `REMOTE_USER`, from every request before any handler runs, from
  any peer and whatever the settings, so a remote repository never forwards it upstream and
  nothing logs it. The spellings are folded together: `REMOTE_USER`, `Remote-User` and
  `remote_user` are one header.
- More than one value or spelling, an empty value, a value longer than 256 bytes, and a value
  with a control character are refused with 401.
- Explicit credentials (Basic, a token, a session) win over the header. The header never signs
  in the internal administrator, whatever the case of the name.
- A user signed in this way is created in the `http-sso` realm while `auto_create_user` is on,
  and is a transient user otherwise. A stored user of the same name is signed in as that user.
  With `sync_ldap_groups`, the user's groups are read from the enabled LDAP group settings and
  replace their LDAP-realm memberships.
- Enabling HTTP SSO while the internal password switch has never been written turns internal
  passwords off, as 7.x does for an SSO provider. Write the switch first
  (`PUT /access/api/v1/config/security/authentication/basic_authentication_enabled`) to keep it.
- Disabling HTTP SSO, or any settings change, applies to the next request.

Bind artifactweave so that only the proxy can reach it, as JFrog's HTTP SSO page advises: every
client that can open a connection from a trusted address can name any user. Never trust a
loopback prefix such as `127.0.0.0/8` when anything else runs on the host, and never trust a
prefix that also holds clients.

The proxy must overwrite the header on every request, clearing a client's copy in every
spelling, and must not send it as an HTTP trailer: artifactweave reads headers only, and a
trailer is never an identity.

nginx drops request headers with underscores unless `underscores_in_headers on;` is set. The
simplest setup names a header with hyphens and keeps the default `underscores_in_headers off`,
which also drops a client's `REMOTE_USER`:

```nginx
location / {
    auth_request /auth;                       # or auth_basic, or your SSO module
    auth_request_set $sso_user $upstream_http_x_auth_user;
    proxy_set_header Remote-User $sso_user;   # set "remote_user_request_variable": "Remote-User"
    proxy_set_header X-Remote-User "";        # clear other spellings a client might send
    proxy_pass http://artifactweave:8082;
}
```

Apache httpd with `mod_auth_*` sets `REMOTE_USER` for the authenticated user; pass it on and
drop the client's copy:

```apache
<Location />
    AuthType Basic                     # or your SSO module
    Require valid-user
    RequestHeader unset REMOTE_USER early
    RequestHeader unset Remote-User early
    RequestHeader set REMOTE_USER "expr=%{REMOTE_USER}"
    ProxyPass http://artifactweave:8082/
</Location>
```

## Docker

The repository-path method is native: `docker push proxy.example.com/<repo>/<image>:<tag>`
reaches `/v2/<repo>/<image>/...` and needs no rewrite rules. Artifactory's own path,
`/artifactory/api/docker/<repo>/v2/...`, is served too. A Docker, OCI or Helm OCI key has
no upper case letters and no `_`, and keys match without regard to case. A key a client
cannot send (a leading `-` or `.`, a trailing separator, or a non-ASCII letter) is
reachable only through the REST API.

The subdomain method (`docker push docker-local.proxy.example.com/<image>:<tag>`) is
enabled with `docker.subdomain_match` and needs `base_url`, whose host is the parent:
the server refuses to start without it. The host the client addressed picks the
repository, while the URLs artifactweave answers with, such as an upload's `Location`, take
their host from `base_url`. A request whose host (the first
`X-Forwarded-Host` value, else `Host`) is `<repo>.<base_url host>`, where `<repo>` is a
Docker, OCI or Helm OCI repository, is for that repository, and `/v2/<image>/...` names
an image in it. Any other host, the parent included, uses the repository path. Forward
the original host, and provide wildcard DNS and a certificate for `*.<base_url host>`; a
repository used this way needs a key that is a valid DNS label.
`GET /artifactory/api/system/configuration/webServer` then reports
`dockerReverseProxyMethod` `SUBDOMAIN`, and `REPOPATHPREFIX` otherwise.
Port-per-repository is currently unsupported and belongs to P28.

`GET /artifactory/api/system/configuration/reverseProxy/nginx` returns a snippet
generated from the reverse proxy settings stored through
`POST /artifactory/api/system/configuration/webServer` (which `platform_reverse_proxy`
uses), and 400 when none are stored or their type is not NGINX.

## Terraform

Forward `/.well-known/terraform.json` at the public host's root as well as the
`/artifactory/api/terraform/...` routes. Native Terraform discovery uses HTTPS, so the
public `base_url` and certificate must describe the host clients use. The discovery
document and backend ping are public even when anonymous repository access is disabled.

Preserve signed download and state-upload URLs, including their query strings. The modern
backend upload is a `PUT` to a `state-versions/<id>/content?token=...` URL without an
Authorization header; its signed capability supplies authorization. An extra proxy login
challenge on that route prevents native state uploads. Registry downloads similarly use
short-lived `?sig=...` URLs. Avoid recording these capability query values in proxy logs.
Any proxy request-size limit must allow the state sizes in use: artifactweave imposes no
20 MiB backend-state ceiling, and native acceptance covers a 21 MiB state.

Pasted-token `terraform login` and saved credentials work through `tfe.v2` account details.
The browser approval/token-page flow (`login.v1`, #262) is not implemented and belongs to
P21, together with npm web approval and enterprise browser authentication. P21 must also
define trusted proxy identity headers for HTTP-SSO; forwarding headers today does not
authenticate a user. P39 owns the full web console. See the
[capability roadmap](../implementation/capability-roadmap.md) for these separate exits.
