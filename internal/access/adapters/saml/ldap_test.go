package saml

import (
	"bytes"
	"context"
	"log/slog"
	"slices"
	"strings"
	"testing"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
	"github.com/weaveplatform/artifactweave/internal/access/core/ldap"
	"github.com/weaveplatform/artifactweave/internal/kernel"
)

// fakeDirectory is LDAPGroups over two group settings, "teams" and
// "down": a search through "teams" finds Devs and ADMINS for alice, and one
// through "down" fails as an unreachable directory does.
type fakeDirectory struct {
	searched []string
	snapErr  error
	// during runs inside each search, before it answers.
	during func()
}

func (f *fakeDirectory) groups() LDAPGroups {
	return LDAPGroups{
		Snapshot: func(context.Context) (ldap.Snapshot, error) {
			if f.snapErr != nil {
				return ldap.Snapshot{}, f.snapErr
			}
			return ldap.Snapshot{Groups: []ldap.GroupSetting{
				{LDAPGroupSetting: accessapi.LDAPGroupSetting{Name: "teams", EnabledLDAP: "corp"}},
				{LDAPGroupSetting: accessapi.LDAPGroupSetting{Name: "down", EnabledLDAP: "closed"}},
			}}, nil
		},
		Search: func(_ context.Context, g accessapi.LDAPGroupSetting, username string) ([]ldap.FoundGroup, error) {
			if f.during != nil {
				f.during()
			}
			f.searched = append(f.searched, g.Name+":"+username)
			if g.Name == "down" {
				return nil, &ldap.DirectoryError{Op: "connect", Reason: "connection refused"}
			}
			return []ldap.FoundGroup{
				{DirectoryGroup: ldap.DirectoryGroup{Name: "Devs"}},
				{DirectoryGroup: ldap.DirectoryGroup{Name: "ADMINS"}},
			}, nil
		},
	}
}

// ldapWorld is a world whose settings accept the group setting names in
// known, and whose adapter searches through dir and logs to logs.
func ldapWorld(t *testing.T, dir *fakeDirectory, logs *bytes.Buffer) *world {
	t.Helper()
	return newWorld(t, func(d *Deps, w *world) {
		w.svc.LDAPGroups = func(_ context.Context, name string) (bool, error) {
			return name == "teams" || name == "down" || name == "gone", nil
		}
		d.Settings = w.svc
		if dir != nil {
			d.LDAP = dir.groups()
		}
		d.Log = slog.New(slog.NewTextHandler(logs, nil))
	})
}

// TestUnitSAMLLoginLDAPGroups: ldap_group_settings adds, in lower case,
// the groups each named setting's search finds for the signed-in user. A
// setting the LDAP snapshot lacks, a directory that cannot answer, an
// unreadable snapshot and an adapter with no directory each skip with a
// warning, and the sign-in still completes. Without sync_groups the
// lookup's groups are still added, and group_attribute's are not.
func TestUnitSAMLLoginLDAPGroups(t *testing.T) {
	t.Run("found, missing and unreachable", func(t *testing.T) {
		dir, logs := &fakeDirectory{}, &bytes.Buffer{}
		w := ldapWorld(t, dir, logs)
		ch := w.setting("corp")
		ch.LDAPGroupSettings = &[]string{"gone", "down", "teams"}
		w.create(ch)
		w.trust("corp", false)
		a, state := w.signIn("corp", user())
		got := signedIn(t, w, w.post("corp", a).Code, state)
		if want := []string{"Ops", "Ghost", "devs", "admins"}; !got.GroupsRead || !slices.Equal(got.Groups, want) {
			t.Fatalf("groups %v (read %v), want %v", got.Groups, got.GroupsRead, want)
		}
		if want := []string{"down:alice", "teams:alice"}; !slices.Equal(dir.searched, want) {
			t.Fatalf("searched %v, want %v", dir.searched, want)
		}
		for _, line := range []string{
			"LDAP group setting missing; skipped", "ldap_group_setting=gone",
			"LDAP group search failed; skipped", "ldap_group_setting=down",
		} {
			if !strings.Contains(logs.String(), line) {
				t.Errorf("log lacks %q:\n%s", line, logs)
			}
		}
		if strings.Contains(logs.String(), "alice") {
			t.Errorf("log names the user:\n%s", logs)
		}
	})
	t.Run("without sync_groups", func(t *testing.T) {
		dir := &fakeDirectory{}
		w := ldapWorld(t, dir, &bytes.Buffer{})
		ch := w.setting("corp")
		ch.SyncGroups = ptr(false)
		ch.LDAPGroupSettings = &[]string{"teams"}
		w.create(ch)
		w.trust("corp", false)
		a, state := w.signIn("corp", user())
		got := signedIn(t, w, w.post("corp", a).Code, state)
		if want := []string{"devs", "admins"}; !got.GroupsRead || !slices.Equal(got.Groups, want) {
			t.Fatalf("groups %v (read %v), want %v", got.Groups, got.GroupsRead, want)
		}
		ps, err := FederatedSource(w.svc, true, testOrigin)(t.Context())
		if err != nil || len(ps) != 1 {
			t.Fatal(ps, err)
		}
		if st, err := ps[0].Settings(t.Context()); err != nil || !st.SyncGroups {
			t.Fatalf("publication would drop the lookup's groups: %+v %v", st, err)
		}
	})
	for _, tc := range []struct {
		name string
		dir  *fakeDirectory
		log  string
	}{
		{"unreadable LDAP settings", &fakeDirectory{snapErr: kernel.ErrStore}, "LDAP settings unreadable; ldap_group_settings skipped"},
		{"no directory", nil, "no LDAP directory; ldap_group_settings skipped"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs := &bytes.Buffer{}
			w := ldapWorld(t, tc.dir, logs)
			ch := w.setting("corp")
			ch.LDAPGroupSettings = &[]string{"teams"}
			w.create(ch)
			w.trust("corp", false)
			a, state := w.signIn("corp", user())
			got := signedIn(t, w, w.post("corp", a).Code, state)
			if want := []string{"Ops", "Ghost"}; !slices.Equal(got.Groups, want) {
				t.Fatalf("groups %v, want %v", got.Groups, want)
			}
			if !strings.Contains(logs.String(), tc.log) {
				t.Fatalf("log lacks %q:\n%s", tc.log, logs)
			}
		})
	}
}
