package app

import "encoding/json"

// samlTestCertificate is a self-signed certificate for idp.example, a
// stand-in for an identity provider's signing certificate. Nothing verifies
// a signature with it: the settings are stored and sign-in arrives with
// SAML-02.
const samlTestCertificate = `-----BEGIN CERTIFICATE-----
MIIBGjCBwaADAgECAgEBMAoGCCqGSM49BAMCMBYxFDASBgNVBAMTC2lkcC5leGFt
cGxlMCAXDTI2MDEwMTAwMDAwMFoYDzIxMjYwMTAxMDAwMDAwWjAWMRQwEgYDVQQD
EwtpZHAuZXhhbXBsZTBZMBMGByqGSM49AgEGCCqGSM49AwEHA0IABFz8+wbCMKgZ
GGEz/AOulXQKQANZQnzbWxpJ2d1dzbINpiZe9F8Mtu00atRNPcnobjsT50cmAWhK
TLqUkoLm19IwCgYIKoZIzj0EAwIDSAAwRQIhAKvtuib0Ph99ryzx2cnzqvwmSbwD
J0TXOPhiZ/XLR2MfAiA2/CnWt5bKHxX0TOnLR3JlpOkswoGcpL5lY1wo5bQW3g==
-----END CERTIFICATE-----`

// samlCertificateJSON is the certificate as a JSON string literal.
var samlCertificateJSON = func() string {
	b, err := json.Marshal(samlTestCertificate)
	if err != nil {
		panic(err)
	}
	return string(b)
}()

// samlBody is a valid SAML setting body named name, with the five fields the
// create operation requires.
func samlBody(name string) string {
	b, err := json.Marshal(map[string]string{
		"name": name, "login_url": "https://idp.example/sso", "logout_url": "https://idp.example/slo",
		"certificate": samlTestCertificate, "service_provider_name": "https://idp.example/entity",
	})
	if err != nil {
		panic(err)
	}
	return string(b)
}

// samlStatusRows covers the SAML settings (#2624, SAML-01). Rows run in
// order against one fixture: Default is created, read, replaced and deleted;
// every operation refuses callers who are not administrators and anonymous
// callers. The settings are stored and inert; sign-in arrives with SAML-02.
func samlStatusRows() []statusCase {
	const (
		list    = "GET /access/api/v1/saml"
		create  = "POST /access/api/v1/saml"
		general = "GET /access/api/v1/saml/general_settings"
		setting = "PUT /access/api/v1/saml/general_settings"
		get     = "GET /access/api/v1/saml/{name}"
		update  = "PUT /access/api/v1/saml/{name}"
		del     = "DELETE /access/api/v1/saml/{name}"
		base    = "/access/api/v1/saml"
	)
	valid := samlBody("Default")
	notCert, err := json.Marshal(map[string]string{
		"name": "Bad", "login_url": "https://idp.example/sso", "logout_url": "https://idp.example/slo",
		"certificate": "not-a-cert", "service_provider_name": "https://idp.example/entity",
	})
	if err != nil {
		panic(err)
	}
	return []statusCase{
		{list, base, "admin", "", 200},
		{list, base, "user", "", 403},
		{list, base, "", "", 401},

		{create, base, "admin", valid, 201},
		{create, base, "admin", valid, 400},
		{create, base, "admin", string(notCert), 400},
		{create, base, "user", valid, 403},
		{create, base, "", valid, 401},

		{general, base + "/general_settings", "admin", "", 200},
		{general, base + "/general_settings", "user", "", 403},
		{general, base + "/general_settings", "", "", 401},

		{setting, base + "/general_settings", "admin", `{"enable":true}`, 204},
		{setting, base + "/general_settings", "admin", `{}`, 400},
		{setting, base + "/general_settings", "user", `{"enable":true}`, 403},
		{setting, base + "/general_settings", "", `{"enable":true}`, 401},

		{get, base + "/Default", "admin", "", 200},
		{get, base + "/missing", "admin", "", 404},
		{get, base + "/Default", "user", "", 403},
		{get, base + "/Default", "", "", 401},

		{update, base + "/Default", "admin", valid, 200},
		{update, base + "/Default", "admin", samlBody("Other"), 400},
		{update, base + "/missing", "admin", samlBody("missing"), 404},
		{update, base + "/Default", "user", valid, 403},
		{update, base + "/Default", "", valid, 401},

		{del, base + "/Default", "user", "", 403},
		{del, base + "/Default", "", "", 401},
		{del, base + "/Default", "admin", "", 204},
		{del, base + "/Default", "admin", "", 404},
	}
}
