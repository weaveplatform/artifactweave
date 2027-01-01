package accesshttp

import (
	"testing"
)

func TestAccLegacyScope(t *testing.T) {
	const own = "jfrt@01234567-89ab-4cde-8f01-23456789abcd"
	for in, want := range map[string]string{
		"member-of-groups:readers,ci": "applied-permissions/groups:readers,ci",
		"member-of-groups:*":          "applied-permissions/user",
		"api:*":                       "applied-permissions/user",
		own + ":admin":                "applied-permissions/admin",
		"api:* member-of-groups:x":    "applied-permissions/user applied-permissions/groups:x",
		"applied-permissions/user":    "applied-permissions/user",
	} {
		if got, err := legacyScope(in, own); err != nil || got != want {
			t.Errorf("legacyScope(%q) = %q, %v, want %q", in, got, err, want)
		}
	}
	for in, want := range map[string]string{
		"jfrt@*:admin":        "Unaccepted scope: 'jfrt@*:admin'",
		"api:* jfrt@0*:admin": "Unaccepted scope: 'jfrt@0*:admin'",
		"jfrt@other:admin": "Admin can create token with admin privileges only on this Artifactory instance: " +
			own + " (requested: jfrt@other)",
	} {
		if got, err := legacyScope(in, own); err == nil || err.Error() != want || got != "" {
			t.Errorf("legacyScope(%q) = %q, %v, want the refusal %q", in, got, err, want)
		}
	}
}
