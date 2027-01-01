package authz

import (
	"context"
	"testing"

	accessapi "github.com/weaveplatform/artifactweave/internal/access/api"
)

// TestUnitWithheldRepositoryIsReadByNoOne: no grant, an administrator's
// included, reads an artifact of a repository whose content is withheld,
// asked for alone, with another action, as a file, a folder or a whole.
// Every other action, every other resource and the repository's visibility
// stay as its permissions give them.
func TestUnitWithheldRepositoryIsReadByNoOne(t *testing.T) {
	ctx := context.Background()
	db := world(t)
	const art = accessapi.ResourceArtifact
	gone := libs
	gone.Withheld = true
	const path = "org/acme/lib/a.jar"
	for name, subject := range map[string]accessapi.Subject{
		"admin": {Name: "root", Admin: true},
		"bob":   {Name: "bob", Groups: []string{"devs"}},
	} {
		t.Run(name, func(t *testing.T) {
			dec, err := New(ctx, Sources{Permissions: db.Permissions(), Groups: db.Groups()}, subject)
			if err != nil {
				t.Fatal(err)
			}
			if !dec.Allows(art, libs, path, r|w) || !dec.AllowsFolder(art, libs, "org", r) || !dec.AllowsAll(art, libs, "org/acme/lib", r|w) {
				t.Fatal("the repository is not readable to begin with")
			}
			if dec.Allows(art, gone, path, r) || dec.Allows(art, gone, path, r|w) ||
				dec.AllowsFolder(art, gone, "org", r) || dec.AllowsFolder(art, gone, "", r) ||
				dec.AllowsAll(art, gone, "org/acme/lib", r) || dec.AllowsAll(art, gone, "org/acme/lib", r|w) {
				t.Error("a withheld repository is read")
			}
			if !dec.Allows(art, gone, path, w) || !dec.AllowsAll(art, gone, "org/acme/lib", w) ||
				dec.Allows(art, gone, path, d) != dec.Allows(art, libs, path, d) ||
				dec.IsRepoVisible(gone) != dec.IsRepoVisible(libs) {
				t.Error("more than reading changed")
			}
		})
	}
	dec, err := New(ctx, Sources{Permissions: db.Permissions(), Groups: db.Groups()}, accessapi.Subject{Name: "root", Admin: true})
	if err != nil {
		t.Fatal(err)
	}
	if !dec.Allows(accessapi.ResourceBuild, gone, path, r) {
		t.Error("another resource's rights changed")
	}
}
