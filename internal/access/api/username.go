package api

import (
	"strings"

	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// AdminUser is the built-in administrator every instance seeds, with the
// password its own bootstrap gives it.
const AdminUser = "admin"

// BuiltinUser reports whether name is one of the users every instance
// seeds for itself: the administrator and anonymous. Each instance's are
// its own, so they cannot be deleted and Access Federation never carries
// them (decision 0025).
func BuiltinUser(name string) bool {
	return SameUsername(name, AdminUser) || SameUsername(name, kernel.AnonymousUser)
}

// FoldUsername is the spelling a user name is stored and matched in: lower
// case. Access compares user names without regard to case and stores them
// in lower case: JFrog's SCIM page says "User names are case-insensitive",
// Get Permissions matches "Usernames ... case-insensitively, group names
// exactly", and RTFACT-29660 (7.55.13) says that a user created "with
// capitalization" is stored lower-case. Group names keep their case
// (#1309).
//
// The rule is here, not only in the access module's model, so that another
// module that compares a user name a client sent with the request's
// principal, as Conan's login does, matches it as the authenticator did.
// strings.ToLower rather than strings.EqualFold, so that matching is
// equality of the spelling the stores hold.
func FoldUsername(name string) string { return strings.ToLower(name) }

// SameUsername reports whether a and b name the same user.
func SameUsername(a, b string) bool { return FoldUsername(a) == FoldUsername(b) }
