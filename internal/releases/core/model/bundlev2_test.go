package model

import (
	"testing"
	"time"
)

// The paths of a version are the captured ones, and the times the stores
// keep are UTC to the millisecond, with the zero time left zero.
func TestUnitBundleV2(t *testing.T) {
	k := VersionKey{Repository: DefaultRepository, Name: "app", Version: "1.0"}
	f := VersionFile{PackageType: "generic", Path: "dir/a.bin"}
	for what, c := range map[string][2]string{
		"Folder":       {k.Folder(), "app/1.0"},
		"ManifestPath": {k.ManifestPath(), "app/1.0/release-bundle.json.evd"},
		"String":       {k.String(), "release-bundles-v2/app/1.0"},
		"SubjectURI":   {f.SubjectURI(), "artifacts/generic/dir/a.bin"},
		"StoredPath":   {f.StoredPath(k), "app/1.0/artifacts/generic/dir/a.bin"},
	} {
		if c[0] != c[1] {
			t.Errorf("%s = %q, want %q", what, c[0], c[1])
		}
	}
	for st, want := range map[VersionStatus]bool{
		VersionDraft: true, VersionStarted: false, VersionCompleted: false,
		VersionFailed: false, VersionDeleting: false, "": false,
	} {
		if got := (Version{Status: st}).Draft(); got != want {
			t.Errorf("Draft with status %q = %t", st, got)
		}
	}

	at := time.Date(2026, 10, 13, 14, 45, 12, 123_987_654, time.FixedZone("BST", 3600))
	want := time.Date(2026, 10, 13, 13, 45, 12, 123_000_000, time.UTC)
	same := func(what string, got, want time.Time) {
		t.Helper()
		if !got.Equal(want) || got.Location() != time.UTC {
			t.Errorf("%s = %v, want %v", what, got, want)
		}
	}
	same("Millis", Millis(at), want)
	if got := Millis(time.Time{}); !got.IsZero() {
		t.Errorf("Millis of the zero time = %v", got)
	}

	v := Version{Key: k, Tag: "rc", Created: at, Updated: at.Add(time.Second)}.Normal()
	same("Version.Created", v.Created, want)
	same("Version.Updated", v.Updated, want.Add(time.Second))
	if !v.CurrentPromotion.IsZero() || v.Key != k || v.Tag != "rc" {
		t.Errorf("Version.Normal = %+v", v)
	}
	v.CurrentPromotion = at
	same("Version.CurrentPromotion", v.Normal().CurrentPromotion, want)

	p := Promotion{Key: k, Stage: "QA", Created: at}.Normal()
	same("Promotion.Created", p.Created, want)
	if p.Key != k || p.Stage != "QA" {
		t.Errorf("Promotion.Normal = %+v", p)
	}

	d := DeletedVersion{Version: Version{Key: k, Created: at}, Files: []VersionFile{f}, DeletedBy: "alice", DeletedAt: at}.Normal()
	same("DeletedVersion.DeletedAt", d.DeletedAt, want)
	same("DeletedVersion.Version.Created", d.Version.Created, want)
	if d.DeletedBy != "alice" || len(d.Files) != 1 || d.Files[0].Path != f.Path {
		t.Errorf("DeletedVersion.Normal = %+v", d)
	}
}
