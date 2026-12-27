package access_test

import (
	"net/http"
	"testing"
)

const (
	lifeUser    = "life-user"
	lifeOther   = "life-other"
	lifeReaders = "life-readers"
)

// lifecycle is the state the five steps of the integrated scenario share:
// one server, one provisioned user, and what that user holds.
type lifecycle struct {
	*firstSignIn
	// session is the browser of the user's SAML sign-in, token the token
	// its approval redeemed, and never the answer a read gets from a user
	// who never held the group.
	session *ssoBrowser
	token   map[string]string
	never   int
	// sent is every SCIM request the steps sent, in order, for the replay.
	sent []lifecycleRequest
}

// lifecycleRequest is one SCIM request of the scenario and its answer.
type lifecycleRequest struct {
	method, path, body string
	status             int
}

// send is the one place a step sends a SCIM request, so a caller that
// repeats the steps sees every one of them.
func (l *lifecycle) send(method, path, body string, want int) {
	l.t.Helper()
	scimOK(l.t, l.h, method, path, l.scim, body, want)
	l.sent = append(l.sent, lifecycleRequest{method, path, body, want})
}

// replayed is step 6: a provisioning client that lost every answer sends
// each request of steps 1 to 5 again, in order. A create answers 409 now
// and every other request as it did (research 45, "Replay, concurrency and
// conflicts"), and the users, the group and its members end as the first
// pass left them: one user of each name, signed in once and not pending
// again, in the group it was in.
func (l *lifecycle) replayed(t *testing.T) {
	t.Helper()
	if len(l.sent) != 8 {
		t.Fatalf("steps 1 to 5 sent %d SCIM requests, want the 8 the replay repeats", len(l.sent))
	}
	users, groups := []string{lifeUser, lifeOther}, []string{lifeReaders, "readers"}
	first := scimStored(t, l.rt, users, groups)
	for _, r := range l.sent {
		want := r.status
		if r.method == http.MethodPost {
			want = http.StatusConflict
		}
		if rec := scimCall(t, l.h, r.method, r.path, l.scim, r.body); rec.Code != want {
			t.Fatalf("the repeat of %s %s answered %d, want %d: %s", r.method, r.path, rec.Code, want, rec.Body)
		}
	}
	if second := scimStored(t, l.rt, users, groups); second != first {
		t.Fatalf("the second pass left:\n%s\nthe first:\n%s", second, first)
	}
	if u, err := l.rt.Store.Users().Get(t.Context(), lifeUser); err != nil || u.SignInPending || u.LastLoggedIn.IsZero() {
		t.Fatalf("after the replay the user is %+v, %v", u, err)
	}
}

func (l *lifecycle) read() int {
	l.t.Helper()
	return do(l.t, l.h, http.MethodGet, linkFile, l.token, "").Code
}

// provisioned is step 1: a provisioning client creates the user and the
// group and puts the user in it; a permission gives the group, and nobody
// else, read on one repository.
func (l *lifecycle) provisioned() {
	l.t.Helper()
	l.send(http.MethodPost, scimUsers, scimUserBody(lifeUser, lifeUser+"@scim.example"), http.StatusCreated)
	l.send(http.MethodPost, scimUsers, scimUserBody(lifeOther, lifeOther+"@scim.example"), http.StatusCreated)
	l.send(http.MethodPost, scimGroups, scimGroupBody(lifeReaders), http.StatusCreated)
	l.send(http.MethodPut, scimGroupPath(lifeReaders), scimGroupBody(lifeReaders, lifeUser), http.StatusOK)
	l.grantOnly(lifeReaders, "libs-local", "npm-login")
	l.never = do(l.t, l.h, http.MethodGet, linkFile, bearerAuth(l.mint(lifeOther)), "").Code
	if l.never == http.StatusOK || l.never == http.StatusUnauthorized {
		l.t.Fatalf("a read without the group answered %d", l.never)
	}
}

// signedInThroughDesignated is step 2: the second provider is refused the user's first
// sign-in, the designated one signs it in, and the token of the npm login
// it approves reads what only the group grants.
func (l *lifecycle) signedInThroughDesignated() {
	l.t.Helper()
	if l.signIn(firstOAuth, lifeUser) {
		l.t.Fatal("the second provider signed the provisioned user in first")
	}
	l.untouched("after the second provider's refusal", lifeUser)
	l.session = l.samlIn(lifeUser)
	l.token = bearerAuth(approveAndRedeem(l.t, l.session))
	if code := l.read(); code != http.StatusOK {
		l.t.Fatalf("the token of the approved login read %d", code)
	}
}

// removedFromGroup is step 3: the same token's next read is refused the
// group's access, and the token still authenticates.
func (l *lifecycle) removedFromGroup() {
	l.t.Helper()
	l.send(http.MethodPut, scimGroupPath(lifeReaders), scimGroupBody(lifeReaders), http.StatusOK)
	if code := l.read(); code != l.never {
		l.t.Fatalf("after the removal the token read %d, want %d", code, l.never)
	}
	if rec := do(l.t, l.h, http.MethodGet, revProbe, l.token, ""); rec.Code != http.StatusOK {
		l.t.Fatalf("after the removal the token no longer authenticates: %d", rec.Code)
	}
}

// deactivated is step 4: back in the group, the user is deactivated. The
// token answers 401, the session cookie signs no approval in, a second
// pending approval is gone and a new sign-in is refused.
func (l *lifecycle) deactivated() {
	l.t.Helper()
	l.send(http.MethodPut, scimGroupPath(lifeReaders), scimGroupBody(lifeReaders, lifeUser), http.StatusOK)
	if code := l.read(); code != http.StatusOK {
		l.t.Fatalf("back in the group the token read %d", code)
	}
	second := l.tab(l.session)
	if !signedInAs(second, lifeUser) {
		l.t.Fatal("the session did not sign a second approval in")
	}
	l.send(http.MethodPatch, scimUsers+"/"+lifeUser, scimDeactivate, http.StatusOK)
	for _, path := range []string{revProbe, linkFile} {
		if rec := do(l.t, l.h, http.MethodGet, path, l.token, ""); rec.Code != http.StatusUnauthorized {
			l.t.Fatalf("after the deactivation the token answered %d on %s", rec.Code, path)
		}
	}
	if signedInAs(l.tab(l.session), lifeUser) {
		l.t.Fatal("the session cookie still signs an approval in")
	}
	if signedInAs(second, lifeUser) {
		l.t.Fatal("the second pending approval is still signed in")
	}
	if l.signIn(firstSAML, lifeUser) {
		l.t.Fatal("a deactivated user signed in through the SAML model")
	}
}

// reactivated is step 5: the old token stays refused and a new sign-in
// works.
func (l *lifecycle) reactivated() {
	l.t.Helper()
	l.send(http.MethodPatch, scimUsers+"/"+lifeUser, scimActivate, http.StatusOK)
	if rec := do(l.t, l.h, http.MethodGet, revProbe, l.token, ""); rec.Code != http.StatusUnauthorized {
		l.t.Fatalf("after the reactivation the old token answered %d", rec.Code)
	}
	if signedInAs(l.tab(l.session), lifeUser) {
		l.t.Fatal("the old session cookie signs an approval in again")
	}
	l.session = l.samlIn(lifeUser)
	l.token = bearerAuth(approveAndRedeem(l.t, l.session))
	if code := l.read(); code != http.StatusOK {
		l.t.Fatalf("the token of the new sign-in read %d", code)
	}
}

// TestAccSCIMLifecycleEndToEnd is the integrated scenario of the lifecycle
// epic, steps 1 to 6, on one server: it can fail after every proof of one
// rule passes alone (research 45, "Deactivation, deletion and membership
// change"). Step 6, the replay, is a subtest so its result is named.
func TestAccSCIMLifecycleEndToEnd(t *testing.T) {
	eachBackend(t, func(t *testing.T, backend string) {
		l := &lifecycle{firstSignIn: newFirstSignInWith(t, backend, firstOptions{setting: firstSAML, kinds: []string{firstSAML, firstOAuth}})}
		l.provisioned()
		l.signedInThroughDesignated()
		l.removedFromGroup()
		l.deactivated()
		l.reactivated()
		t.Run("replay", l.replayed)
	})
}
