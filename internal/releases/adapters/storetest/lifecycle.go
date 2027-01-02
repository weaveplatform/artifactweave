package storetest

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/weaveplatform/artifactweave/internal/kernel"
	"github.com/weaveplatform/artifactweave/internal/platform/testkit/storekit"
	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
	"github.com/weaveplatform/artifactweave/internal/releases/core/port"
)

// runLifecycle is the contract of the release bundle v2 stores (decision
// 0046): versions, their files, their promotions with the files each has at
// its targets, and deleted versions.
func runLifecycle(t *testing.T, newStore Factory) {
	t.Run("Lifecycle", func(t *testing.T) {
		for name, test := range map[string]func(*testing.T, port.Store){
			"Versions":                    testV2Versions,
			"VersionList":                 testV2VersionList,
			"VersionFilters":              testV2VersionFilters,
			"Groups":                      testV2Groups,
			"Names":                       testV2Names,
			"Files":                       testV2Files,
			"FilesListByPath":             testV2FilesListByPath,
			"Containing":                  testV2Containing,
			"Promotions":                  testV2Promotions,
			"PromotionList":               testV2PromotionList,
			"PromotedFiles":               testV2PromotedFiles,
			"Protecting":                  testV2Protecting,
			"PromotionMarks":              testV2PromotionMarks,
			"ProtectingBelow":             testV2ProtectingBelow,
			"DropMoved":                   testV2DropMoved,
			"ByStage":                     testV2ByStage,
			"DeleteVersionCascades":       testV2DeleteVersionCascades,
			"DeletePromotionKeepsVersion": testV2DeletePromotionKeepsVersion,
			"DeletedVersions":             testV2DeletedVersions,
			"SetProject":                  testV2SetProject,
			"ForgetRepository":            testV2ForgetRepository,
			"Transactions":                testV2Transactions,
		} {
			t.Run(name, func(t *testing.T) { test(t, newStore(t)) })
		}
	})
}

// everything is a window wider than any list of these tests.
var everything = port.Window{Limit: 100}

// errRollback ends a transaction whose writes a suite expects to be gone.
var errRollback = errors.New("rolled back")

// sameV2 stops the test when got differs from want. The v2 stores keep
// times to the millisecond, coarser than storekit.Want's microsecond, so
// the caller gives want as the store returns it (Normal, model.Millis).
func sameV2[V any](t *testing.T, what string, want, got V) {
	t.Helper()
	if diff := cmp.Diff(want, got, storekit.Opts); diff != "" {
		t.Fatalf("%s (-want +got):\n%s", what, diff)
	}
}

func v2Key(repository, name, version string) model.VersionKey {
	return model.VersionKey{Repository: repository, Name: name, Version: version}
}

// fxVersion is a completed version created at storekit.At(i), a time with
// digits below the millisecond in a zone that is not UTC.
func fxVersion(k model.VersionKey, i int) model.Version {
	return model.Version{
		Key: k, ProjectKey: "alpha", Origin: model.BundleSource, Status: model.VersionCompleted,
		Messages: []string{"first", "second"}, Tag: "nightly", KeyName: model.DefaultKeyName,
		ManifestSHA256: "9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08",
		ServiceID:      "jfrt@01", CreatedBy: "alice",
		Created: storekit.At(i), Updated: storekit.At(i + 1), ArtifactCount: 2,
		ReleaseStatus: model.PreRelease,
	}
}

func fxFile(packageType, path, sha string, position int) model.VersionFile {
	return model.VersionFile{
		PackageType: packageType, Path: path, SourceRepository: "generic-dev", SHA256: sha,
		Size: 1 << 33, PackageName: "app", PackageVersion: "1.0", Role: "STANDALONE",
		SourceIDs: []int{0, 2}, Position: position,
		Properties: []model.Property{{Key: "build.name", Values: []string{"ci", "nightly"}}},
		// As a store returns it: fxFileAt proves what a store does with a
		// time that is finer or in another zone.
		SourceCreated: model.Millis(storekit.At(position)),
	}
}

// fxPromotion is a completed promotion of k to stage created at
// storekit.At(i).
func fxPromotion(k model.VersionKey, stage string, i int) model.Promotion {
	return model.Promotion{
		Key: k, Created: storekit.At(i), Stage: stage, SourceStage: "DEV",
		Status: model.PromotionCompleted, Messages: []string{"done"}, Operation: model.PromotionCopy,
		IncludedRepositories: []string{"generic-qa"}, ExcludedRepositories: []string{"generic-tmp"},
		Properties: []model.Property{{Key: "ticket", Values: []string{"T-1"}}},
		KeyName:    model.DefaultKeyName, ServiceID: "jfrt@01", CreatedBy: "alice",
		OverwriteStrategy: model.OverwriteAll, IncludedPaths: []string{"a/**"}, ExcludedPaths: []string{"**/*.tmp"},
		FinalizedDraft: true,
	}
}

func versionKeys(vs []model.Version) []model.VersionKey {
	out := make([]model.VersionKey, 0, len(vs))
	for _, v := range vs {
		out = append(out, v.Key)
	}
	return out
}

// promotionIDs names each of ps by its version and its creation time as an
// offset from storekit.Base, "app/1.0@3m0s" for one created at storekit.At(3).
func promotionIDs(ps []model.Promotion) []string {
	out := make([]string, 0, len(ps))
	for _, p := range ps {
		out = append(out, p.Key.Name+"/"+p.Key.Version+"@"+p.Created.Sub(model.Millis(storekit.Base)).String())
	}
	return out
}

func testV2Versions(t *testing.T, s port.Store) {
	ctx := context.Background()
	vs := s.Versions()
	k := v2Key("release-bundles-v2", "app", "1.0")
	v := fxVersion(k, 0)
	storekit.Must(t, vs.Create(ctx, v))
	got := storekit.Get[model.Version](t)(vs.Get(ctx, k))
	sameV2(t, "Get", v.Normal(), got)
	if got.Created.Nanosecond()%int(time.Millisecond) != 0 || got.Created.Location() != time.UTC {
		t.Fatalf("Created = %v, want UTC to the millisecond", got.Created)
	}
	if !got.CurrentPromotion.IsZero() {
		t.Fatalf("CurrentPromotion of a version never promoted = %v", got.CurrentPromotion)
	}

	// The key is taken whatever the status of the version that holds it.
	failed := v
	failed.Status = model.VersionFailed
	storekit.Must(t, vs.Update(ctx, failed))
	storekit.WantErr(t, vs.Create(ctx, fxVersion(k, 5)), kernel.ErrConflict)
	sameV2(t, "the version after a refused create", failed.Normal(), storekit.Get[model.Version](t)(vs.Get(ctx, k)))

	// Names, versions and repositories compare exactly.
	for _, other := range []model.VersionKey{
		v2Key("release-bundles-v2", "App", "1.0"),
		v2Key("release-bundles-v2", "app", "1.0 "),
		v2Key("alpha-release-bundles-v2", "app", "1.0"),
	} {
		_, err := vs.Get(ctx, other)
		storekit.WantErr(t, err, kernel.ErrNotFound)
		_, err = vs.GetForUpdate(ctx, other)
		storekit.WantErr(t, err, kernel.ErrNotFound)
		storekit.WantErr(t, vs.Update(ctx, fxVersion(other, 0)), kernel.ErrNotFound)
		storekit.WantErr(t, vs.Delete(ctx, other), kernel.ErrNotFound)
	}
	storekit.Must(t, vs.Create(ctx, fxVersion(v2Key("alpha-release-bundles-v2", "app", "1.0"), 1)))

	// Update writes every field but the key, the three a promotion sets
	// among them, and empties a list.
	changed := model.Version{
		Key: k, Origin: model.BundleReceived, Status: model.VersionDeleting, Tag: "",
		KeyName: "other", CreatedBy: "bob", Created: storekit.At(7), Updated: storekit.At(8),
		CurrentStage: "PROD", CurrentPromotion: storekit.At(9), ReleaseStatus: model.Released,
	}
	storekit.Must(t, vs.Update(ctx, changed))
	sameV2(t, "Get after Update", changed.Normal(), storekit.Get[model.Version](t)(vs.Get(ctx, k)))
	if changed.Draft() || !(model.Version{Status: model.VersionDraft}).Draft() {
		t.Fatal("Draft does not follow the status")
	}

	// GetForUpdate reads as Get does, outside a transaction and inside one,
	// and a name is locked only inside one.
	sameV2(t, "GetForUpdate", changed.Normal(), storekit.Get[model.Version](t)(vs.GetForUpdate(ctx, k)))
	storekit.WantErr(t, vs.LockName(ctx, k.Repository, "new"), kernel.ErrStore)
	storekit.Must(t, s.Tx(ctx, func(ctx context.Context) error {
		storekit.Must(t, s.Versions().LockName(ctx, k.Repository, "new"))
		storekit.Must(t, s.Versions().LockName(ctx, k.Repository, "new"))
		sameV2(t, "GetForUpdate in a transaction", changed.Normal(),
			storekit.Get[model.Version](t)(s.Versions().GetForUpdate(ctx, k)))
		return nil
	}))

	storekit.Must(t, vs.Delete(ctx, k))
	_, err := vs.Get(ctx, k)
	storekit.WantErr(t, err, kernel.ErrNotFound)
	storekit.Must(t, vs.Create(ctx, v))
}

func testV2VersionList(t *testing.T, s port.Store) {
	ctx := context.Background()
	vs := s.Versions()
	const repo = "release-bundles-v2"
	put := func(name, version string, i int, edit func(*model.Version)) model.VersionKey {
		t.Helper()
		v := fxVersion(v2Key(repo, name, version), i)
		if edit != nil {
			edit(&v)
		}
		storekit.Must(t, vs.Create(ctx, v))
		return v.Key
	}
	a1 := put("app", "1.0", 3, func(v *model.Version) {
		v.CreatedBy, v.CurrentStage, v.CurrentPromotion = "carol", "QA", storekit.At(20)
	})
	a2 := put("app", "2.0", 1, func(v *model.Version) {
		v.CreatedBy, v.Status, v.Tag = "alice", model.VersionDraft, "rc"
	})
	// Two versions created in the same millisecond, apart only below it.
	b1 := put("base", "1.0", 2, func(v *model.Version) {
		v.CreatedBy, v.CurrentStage, v.CurrentPromotion = "bob", "PROD", storekit.At(30)
		v.ReleaseStatus = model.Released
	})
	b2 := put("base", "0.9", 2, func(v *model.Version) {
		v.Created = v.Created.Add(300 * time.Microsecond)
		v.CreatedBy, v.Origin, v.Status = "bob", model.BundleReceived, model.VersionFailed
	})
	storekit.Must(t, vs.Create(ctx, fxVersion(v2Key("alpha-release-bundles-v2", "app", "1.0"), 9)))

	list := func(q port.VersionQuery) ([]model.VersionKey, int) {
		t.Helper()
		q.Repository = repo
		if q.Limit == 0 {
			q.Window = everything
		}
		got, total, err := vs.List(ctx, q)
		storekit.Must(t, err)
		return versionKeys(got), total
	}
	for _, tc := range []struct {
		what string
		q    port.VersionQuery
		want []model.VersionKey
	}{
		{"the default order, newest first", port.VersionQuery{}, []model.VersionKey{a1, b2, b1, a2}},
		{"created ascending", port.VersionQuery{OrderBy: port.OrderCreated, Asc: true}, []model.VersionKey{a2, b2, b1, a1}},
		{"created_by", port.VersionQuery{OrderBy: port.OrderCreatedBy}, []model.VersionKey{a1, b2, b1, a2}},
		{"created_by ascending", port.VersionQuery{OrderBy: port.OrderCreatedBy, Asc: true}, []model.VersionKey{a2, b2, b1, a1}},
		{"name", port.VersionQuery{OrderBy: port.OrderName}, []model.VersionKey{b2, b1, a1, a2}},
		{"name ascending", port.VersionQuery{OrderBy: port.OrderName, Asc: true}, []model.VersionKey{a1, a2, b2, b1}},
		{"version", port.VersionQuery{OrderBy: port.OrderVersion}, []model.VersionKey{a2, a1, b1, b2}},
		{"version ascending", port.VersionQuery{OrderBy: port.OrderVersion, Asc: true}, []model.VersionKey{b2, a1, b1, a2}},
		{"promotion time", port.VersionQuery{OrderBy: port.OrderPromotionCreated}, []model.VersionKey{b1, a1, a2, b2}},
		// A version never promoted is last in both directions.
		{"promotion time ascending", port.VersionQuery{OrderBy: port.OrderPromotionCreated, Asc: true}, []model.VersionKey{a1, b1, a2, b2}},
		{"one name", port.VersionQuery{Name: "base"}, []model.VersionKey{b2, b1}},
		{"an origin", port.VersionQuery{Origin: model.BundleReceived}, []model.VersionKey{b2}},
		{"a tag", port.VersionQuery{Tag: "rc"}, []model.VersionKey{a2}},
		{"a release status", port.VersionQuery{ReleaseStatus: model.Released}, []model.VersionKey{b1}},
		{"a stage", port.VersionQuery{Stage: "QA"}, []model.VersionKey{a1}},
		{"statuses", port.VersionQuery{Statuses: []model.VersionStatus{model.VersionDraft, model.VersionFailed}}, []model.VersionKey{b2, a2}},
		{"filters together", port.VersionQuery{Name: "base", Statuses: []model.VersionStatus{model.VersionCompleted}}, []model.VersionKey{b1}},
		{"nothing", port.VersionQuery{Name: "none"}, nil},
	} {
		got, total := list(tc.q)
		sameV2(t, tc.what, tc.want, got)
		if total != len(tc.want) {
			t.Fatalf("%s: total %d, want %d", tc.what, total, len(tc.want))
		}
	}

	// A window is a part of the list; the total is the whole list's.
	got, total := list(port.VersionQuery{Window: port.Window{Offset: 1, Limit: 2}})
	sameV2(t, "a window", []model.VersionKey{b2, b1}, got)
	if total != 4 {
		t.Fatalf("a window's total %d, want 4", total)
	}
	got, total = list(port.VersionQuery{Window: port.Window{Offset: 9, Limit: 2}})
	if len(got) != 0 || total != 4 {
		t.Fatalf("a window past the end: %v, total %d", got, total)
	}
	// The list returns whole versions.
	full, _, err := vs.List(ctx, port.VersionQuery{Repository: repo, Name: "app", Tag: "rc", Window: everything})
	storekit.Must(t, err)
	sameV2(t, "a listed version", []model.Version{storekit.Get[model.Version](t)(vs.Get(ctx, a2))}, full)

	for what, q := range map[string]port.VersionQuery{
		"an unknown order":    {Repository: repo, OrderBy: "size", Window: everything},
		"no limit":            {Repository: repo},
		"a negative limit":    {Repository: repo, Window: port.Window{Limit: -1}},
		"a negative offset":   {Repository: repo, Window: port.Window{Offset: -1, Limit: 1}},
		"no repository":       {Window: everything},
		"a promotion order":   {Repository: repo, OrderBy: port.OrderEnvironment, Window: everything},
		"the deleted order":   {Repository: repo, OrderBy: port.OrderDeleted, Window: everything},
		"an order's SQL text": {Repository: repo, OrderBy: "created_ms", Window: everything},
	} {
		if _, _, err := vs.List(ctx, q); !errors.Is(err, kernel.ErrInvalid) {
			t.Fatalf("List with %s: %v, want %v", what, err, kernel.ErrInvalid)
		}
	}
}

func testV2Names(t *testing.T, s port.Store) {
	ctx := context.Background()
	vs := s.Versions()
	const repo = "release-bundles-v2"
	for i, c := range []struct {
		repository, name, version string
		status                    model.VersionStatus
	}{
		{repo, "zeta", "1", model.VersionCompleted},
		{repo, "app", "1", model.VersionCompleted},
		{repo, "app", "2", model.VersionDraft},
		{repo, "draft", "1", model.VersionDraft},
		{repo, "Zeta", "1", model.VersionFailed},
		{"alpha-release-bundles-v2", "other", "1", model.VersionCompleted},
	} {
		v := fxVersion(v2Key(c.repository, c.name, c.version), i)
		v.Status = c.status
		storekit.Must(t, vs.Create(ctx, v))
	}
	names := func(repository string, statuses ...model.VersionStatus) []string {
		t.Helper()
		return storekit.Get[[]string](t)(vs.Names(ctx, repository, statuses))
	}
	sameV2(t, "every status", []string{"Zeta", "app", "draft", "zeta"}, names(repo))
	sameV2(t, "one status", []string{"app", "zeta"}, names(repo, model.VersionCompleted))
	sameV2(t, "two statuses", []string{"Zeta", "app", "draft"}, names(repo, model.VersionDraft, model.VersionFailed))
	sameV2(t, "a status no version has", []string{}, names(repo, model.VersionDeleting))
	sameV2(t, "another repository", []string{"other"}, names("alpha-release-bundles-v2"))
	sameV2(t, "an empty repository", []string{}, names("none"))
}

func testV2Files(t *testing.T, s port.Store) {
	ctx := context.Background()
	fs := s.VersionFiles()
	k := v2Key("release-bundles-v2", "app", "1.0")
	other := v2Key("release-bundles-v2", "app", "2.0")
	storekit.Must(t, s.Versions().Create(ctx, fxVersion(k, 0)))
	storekit.Must(t, s.Versions().Create(ctx, fxVersion(other, 1)))
	list := func(k model.VersionKey, w port.Window) ([]model.VersionFile, int) {
		t.Helper()
		got, total, err := fs.List(ctx, k, w)
		storekit.Must(t, err)
		return got, total
	}

	got, total := list(k, everything)
	if len(got) != 0 || total != 0 {
		t.Fatalf("a version without files lists %v, total %d", got, total)
	}
	storekit.Must(t, fs.Add(ctx, k, nil))

	// Files list by position, and then by package type and path.
	c := fxFile("generic", "c.bin", "cc", 2)
	a := fxFile("generic", "a.bin", "aa", 1)
	b := fxFile("generic", "b.bin", "bb", 0)
	tie := fxFile("docker", "z/manifest.json", "dd", 1)
	bare := model.VersionFile{PackageType: "npm", Path: "p.tgz", Position: 3}
	// A source's creation time is kept to the millisecond, in UTC.
	fine := c
	fine.SourceCreated = storekit.At(2)
	storekit.Must(t, fs.Add(ctx, k, []model.VersionFile{fine, a}))
	storekit.Must(t, fs.Add(ctx, k, []model.VersionFile{b, tie, bare}))
	all := []model.VersionFile{b, tie, a, c, bare}
	got, total = list(k, everything)
	sameV2(t, "List", all, got)
	if total != 5 {
		t.Fatalf("total %d, want 5", total)
	}
	if got[0].SubjectURI() != "artifacts/generic/b.bin" ||
		got[0].StoredPath(k) != "app/1.0/artifacts/generic/b.bin" {
		t.Fatalf("subject %q stored at %q", got[0].SubjectURI(), got[0].StoredPath(k))
	}
	got, total = list(k, port.Window{Offset: 1, Limit: 2})
	sameV2(t, "a window", all[1:3], got)
	if total != 5 {
		t.Fatalf("a window's total %d, want 5", total)
	}
	got, _ = list(k, port.Window{Offset: 7, Limit: 2})
	if len(got) != 0 {
		t.Fatalf("a window past the end: %v", got)
	}

	// The same path under another package type is another file, and the
	// same file belongs to another version.
	storekit.Must(t, fs.Add(ctx, other, []model.VersionFile{a, fxFile("maven", "a.bin", "aa", 0)}))

	// A file stored already, or given twice, adds nothing.
	fresh := fxFile("generic", "fresh.bin", "ee", 9)
	storekit.WantErr(t, fs.Add(ctx, k, []model.VersionFile{fresh, a}), kernel.ErrConflict)
	storekit.WantErr(t, fs.Add(ctx, k, []model.VersionFile{fresh, fresh}), kernel.ErrConflict)
	storekit.WantErr(t, fs.Replace(ctx, k, []model.VersionFile{fresh, fresh}), kernel.ErrConflict)
	got, _ = list(k, everything)
	sameV2(t, "the files after refused writes", all, got)

	storekit.Must(t, fs.Replace(ctx, k, []model.VersionFile{fresh, a}))
	got, total = list(k, everything)
	sameV2(t, "the files after Replace", []model.VersionFile{a, fresh}, got)
	if total != 2 {
		t.Fatalf("total after Replace %d, want 2", total)
	}
	got, _ = list(other, everything)
	if len(got) != 2 {
		t.Fatalf("Replace changed another version's files: %v", got)
	}
	storekit.Must(t, fs.Replace(ctx, k, nil))
	got, total = list(k, everything)
	if len(got) != 0 || total != 0 {
		t.Fatalf("after Replace with nothing: %v, total %d", got, total)
	}

	missing := v2Key("release-bundles-v2", "app", "9.9")
	storekit.WantErr(t, fs.Add(ctx, missing, []model.VersionFile{a}), kernel.ErrNotFound)
	storekit.WantErr(t, fs.Replace(ctx, missing, nil), kernel.ErrNotFound)
	_, _, err := fs.List(ctx, missing, everything)
	storekit.WantErr(t, err, kernel.ErrNotFound)
	_, _, err = fs.List(ctx, k, port.Window{})
	storekit.WantErr(t, err, kernel.ErrInvalid)
}

// testV2FilesListByPath: the files list by path, source repository and
// package type, each compared byte by byte, whatever order they were stored
// in and whatever their positions are; a window cuts that one order, and the
// total is the whole version's.
func testV2FilesListByPath(t *testing.T, s port.Store) {
	ctx := context.Background()
	fs := s.VersionFiles()
	k := v2Key("release-bundles-v2", "app", "1.0")
	storekit.Must(t, s.Versions().Create(ctx, fxVersion(k, 0)))
	file := func(packageType, path, source string, position int) model.VersionFile {
		f := fxFile(packageType, path, "aa", position)
		f.SourceRepository = source
		return f
	}
	// Upper case sorts before lower and "-" before "/", as no locale has it.
	want := []model.VersionFile{
		file("generic", "B.bin", "libs", 7),
		file("generic", "a-b.bin", "libs", 0),
		file("generic", "a/b.bin", "Zeta", 6),
		file("maven", "a/b.bin", "alpha", 5),
		file("docker", "a/b.bin", "libs", 4),
		file("npm", "a/b.bin", "libs", 1),
		file("generic", "c.bin", "libs", 2),
	}
	storekit.Must(t, fs.Add(ctx, k, []model.VersionFile{want[6], want[2], want[5], want[0]}))
	storekit.Must(t, fs.Add(ctx, k, []model.VersionFile{want[1], want[4], want[3]}))
	for _, c := range []struct {
		name string
		w    port.Window
		want []model.VersionFile
	}{
		{"every file", everything, want},
		{"the first window", port.Window{Limit: 3}, want[:3]},
		{"a later window", port.Window{Offset: 3, Limit: 3}, want[3:6]},
		{"the last window", port.Window{Offset: 6, Limit: 3}, want[6:]},
		{"past the end", port.Window{Offset: 7, Limit: 3}, []model.VersionFile{}},
	} {
		got, total, err := fs.ListByPath(ctx, k, c.w)
		storekit.Must(t, err)
		if total != len(want) {
			t.Errorf("%s: total %d, want %d", c.name, total, len(want))
		}
		sameV2(t, c.name, c.want, got)
	}
	_, _, err := fs.ListByPath(ctx, v2Key("release-bundles-v2", "app", "9.9"), everything)
	storekit.WantErr(t, err, kernel.ErrNotFound)
	_, _, err = fs.ListByPath(ctx, k, port.Window{})
	storekit.WantErr(t, err, kernel.ErrInvalid)
}

func testV2Containing(t *testing.T, s port.Store) {
	ctx := context.Background()
	fs := s.VersionFiles()
	const repo, project = "release-bundles-v2", "alpha-release-bundles-v2"
	file := func(sourceRepository, path, sha string) model.VersionFile {
		f := fxFile("generic", path, sha, 0)
		f.SourceRepository = sourceRepository
		return f
	}
	app1, app2, base, alpha := v2Key(repo, "app", "1.0"), v2Key(repo, "app", "2.0"),
		v2Key(repo, "base", "1.0"), v2Key(project, "app", "1.0")
	for i, c := range []struct {
		k     model.VersionKey
		files []model.VersionFile
	}{
		{app2, []model.VersionFile{file("generic-dev", "a.bin", "aa"), file("generic-dev", "b.bin", "bb")}},
		{app1, []model.VersionFile{file("generic-dev", "a.bin", "aa")}},
		// The same content from another repository and path, and other
		// content at the first path.
		{base, []model.VersionFile{file("generic-qa", "copy/a.bin", "aa"), file("generic-qa", "a.bin", "zz")}},
		{alpha, []model.VersionFile{file("generic-dev", "a.bin", "aa")}},
	} {
		storekit.Must(t, s.Versions().Create(ctx, fxVersion(c.k, i)))
		storekit.Must(t, fs.Add(ctx, c.k, c.files))
	}
	for _, tc := range []struct {
		what                                    string
		repository, sha, sourceRepository, path string
		want                                    []model.VersionKey
	}{
		{"a sha256", repo, "aa", "", "", []model.VersionKey{app1, app2, base}},
		{"a sha256 in every repository", "", "aa", "", "", []model.VersionKey{alpha, app1, app2, base}},
		{"a sha256 and its source repository", repo, "aa", "generic-qa", "", []model.VersionKey{base}},
		{"a sha256 and its path", repo, "aa", "", "a.bin", []model.VersionKey{app1, app2}},
		{"a sha256, repository and path", repo, "aa", "generic-dev", "a.bin", []model.VersionKey{app1, app2}},
		{"a sha256 that is not at the path", repo, "bb", "generic-dev", "a.bin", nil},
		{"a source repository and path", repo, "", "generic-qa", "a.bin", []model.VersionKey{base}},
		{"a source repository and path in every repository", "", "", "generic-dev", "a.bin", []model.VersionKey{alpha, app1, app2}},
		{"a path alone, from whichever repository", repo, "", "", "a.bin", []model.VersionKey{app1, app2, base}},
		{"a path that is only the start of one", repo, "", "", "copy", nil},
		{"an unknown sha256", repo, "ff", "", "", nil},
		{"another storing repository", "none", "aa", "", "", nil},
	} {
		got, err := fs.Containing(ctx, tc.repository, tc.sha, tc.sourceRepository, tc.path)
		storekit.Must(t, err)
		sameV2(t, tc.what, tc.want, got)
	}
	for _, c := range [][2]string{{"", ""}, {"generic-dev", ""}} {
		_, err := fs.Containing(ctx, repo, "", c[0], c[1])
		storekit.WantErr(t, err, kernel.ErrInvalid)
	}
}

func testV2Promotions(t *testing.T, s port.Store) {
	ctx := context.Background()
	ps := s.Promotions()
	k := v2Key("release-bundles-v2", "app", "1.0")
	storekit.Must(t, s.Versions().Create(ctx, fxVersion(k, 0)))

	_, err := ps.Latest(ctx, k)
	storekit.WantErr(t, err, kernel.ErrNotFound)

	p := fxPromotion(k, "QA", 1)
	storekit.Must(t, ps.Create(ctx, p))
	got := storekit.Get[model.Promotion](t)(ps.Get(ctx, k, p.Created))
	sameV2(t, "Get", p.Normal(), got)
	if got.Created.Nanosecond()%int(time.Millisecond) != 0 || got.Created.Location() != time.UTC {
		t.Fatalf("Created = %v, want UTC to the millisecond", got.Created)
	}

	// A promotion is addressed to the millisecond: a time apart only below
	// it is the same promotion, and one a millisecond on is another.
	within := p.Created.Add(400 * time.Microsecond)
	sameV2(t, "Get within the millisecond", p.Normal(), storekit.Get[model.Promotion](t)(ps.Get(ctx, k, within)))
	again := fxPromotion(k, "PROD", 1)
	again.Created = within
	storekit.WantErr(t, ps.Create(ctx, again), kernel.ErrConflict)
	sameV2(t, "the promotion after a refused create", p.Normal(), storekit.Get[model.Promotion](t)(ps.Get(ctx, k, p.Created)))
	next := p.Created.Add(time.Millisecond)
	_, err = ps.Get(ctx, k, next)
	storekit.WantErr(t, err, kernel.ErrNotFound)

	// Update writes every field but the address, and empties a list.
	changed := model.Promotion{
		Key: k, Created: within, Stage: "PROD", Status: model.PromotionFailed,
		Messages: []string{"no such repository"}, Operation: model.PromotionMove, CreatedBy: "bob",
	}
	storekit.Must(t, ps.Update(ctx, changed))
	sameV2(t, "Get after Update", changed.Normal(), storekit.Get[model.Promotion](t)(ps.Get(ctx, k, p.Created)))

	// Latest is the newest COMPLETED promotion, whatever was created since.
	_, err = ps.Latest(ctx, k)
	storekit.WantErr(t, err, kernel.ErrNotFound)
	done := fxPromotion(k, "QA", 3)
	storekit.Must(t, ps.Create(ctx, done))
	storekit.Must(t, ps.Create(ctx, fxPromotion(k, "DEV", 2)))
	for i, st := range []model.PromotionStatus{model.PromotionStarted, model.PromotionFailed} {
		later := fxPromotion(k, "PROD", 4+i)
		later.Status = st
		storekit.Must(t, ps.Create(ctx, later))
	}
	sameV2(t, "Latest", done.Normal(), storekit.Get[model.Promotion](t)(ps.Latest(ctx, k)))
	// Another version's promotions are not this one's.
	other := v2Key("release-bundles-v2", "app", "2.0")
	storekit.Must(t, s.Versions().Create(ctx, fxVersion(other, 0)))
	storekit.Must(t, ps.Create(ctx, fxPromotion(other, "PROD", 9)))
	sameV2(t, "Latest beside another version", done.Normal(), storekit.Get[model.Promotion](t)(ps.Latest(ctx, k)))
	_, err = ps.Get(ctx, k, storekit.At(9))
	storekit.WantErr(t, err, kernel.ErrNotFound)

	missing := v2Key("release-bundles-v2", "app", "9.9")
	storekit.WantErr(t, ps.Create(ctx, fxPromotion(missing, "QA", 1)), kernel.ErrNotFound)
	_, err = ps.Latest(ctx, missing)
	storekit.WantErr(t, err, kernel.ErrNotFound)
	storekit.WantErr(t, ps.Update(ctx, fxPromotion(k, "QA", 8)), kernel.ErrNotFound)
	storekit.WantErr(t, ps.Delete(ctx, k, storekit.At(8)), kernel.ErrNotFound)

	storekit.Must(t, ps.Delete(ctx, k, done.Created))
	_, err = ps.Get(ctx, k, done.Created)
	storekit.WantErr(t, err, kernel.ErrNotFound)
	storekit.WantErr(t, ps.Delete(ctx, k, done.Created), kernel.ErrNotFound)
	sameV2(t, "Latest once the completed promotion after it is deleted",
		fxPromotion(k, "DEV", 2).Normal(), storekit.Get[model.Promotion](t)(ps.Latest(ctx, k)))
}

func testV2PromotionList(t *testing.T, s port.Store) {
	ctx := context.Background()
	ps := s.Promotions()
	const repo = "release-bundles-v2"
	v1, v2 := v2Key(repo, "app", "1.0"), v2Key(repo, "app", "2.0")
	for _, k := range []model.VersionKey{v1, v2, v2Key(repo, "base", "1.0"), v2Key("alpha-release-bundles-v2", "app", "1.0")} {
		storekit.Must(t, s.Versions().Create(ctx, fxVersion(k, 0)))
	}
	put := func(k model.VersionKey, stage, by string, i int) {
		t.Helper()
		p := fxPromotion(k, stage, i)
		p.CreatedBy = by
		storekit.Must(t, ps.Create(ctx, p))
	}
	put(v1, "QA", "bob", 1)
	put(v1, "PROD", "alice", 4)
	put(v2, "QA", "alice", 2)
	// Two versions promoted in the same millisecond.
	put(v2, "DEV", "carol", 1)
	put(v2Key(repo, "base", "1.0"), "QA", "alice", 3)
	put(v2Key("alpha-release-bundles-v2", "app", "1.0"), "QA", "alice", 5)

	list := func(q port.PromotionQuery) ([]string, int) {
		t.Helper()
		q.Repository, q.Name = repo, "app"
		if q.Limit == 0 {
			q.Window = everything
		}
		got, total, err := ps.List(ctx, q)
		storekit.Must(t, err)
		return promotionIDs(got), total
	}
	for _, tc := range []struct {
		what string
		q    port.PromotionQuery
		want []string
	}{
		{"the default order, newest first", port.PromotionQuery{}, []string{"app/1.0@4m0s", "app/2.0@2m0s", "app/1.0@1m0s", "app/2.0@1m0s"}},
		{"created ascending", port.PromotionQuery{Asc: true}, []string{"app/1.0@1m0s", "app/2.0@1m0s", "app/2.0@2m0s", "app/1.0@4m0s"}},
		{"created_by", port.PromotionQuery{OrderBy: port.OrderCreatedBy}, []string{"app/2.0@1m0s", "app/1.0@1m0s", "app/1.0@4m0s", "app/2.0@2m0s"}},
		{"created_by ascending", port.PromotionQuery{OrderBy: port.OrderCreatedBy, Asc: true}, []string{"app/2.0@2m0s", "app/1.0@4m0s", "app/1.0@1m0s", "app/2.0@1m0s"}},
		{"stage", port.PromotionQuery{OrderBy: port.OrderEnvironment}, []string{"app/2.0@2m0s", "app/1.0@1m0s", "app/1.0@4m0s", "app/2.0@1m0s"}},
		{"stage ascending", port.PromotionQuery{OrderBy: port.OrderEnvironment, Asc: true}, []string{"app/2.0@1m0s", "app/1.0@4m0s", "app/1.0@1m0s", "app/2.0@2m0s"}},
		{"version", port.PromotionQuery{OrderBy: port.OrderVersion}, []string{"app/2.0@2m0s", "app/2.0@1m0s", "app/1.0@4m0s", "app/1.0@1m0s"}},
		{"version ascending", port.PromotionQuery{OrderBy: port.OrderVersion, Asc: true}, []string{"app/1.0@1m0s", "app/1.0@4m0s", "app/2.0@1m0s", "app/2.0@2m0s"}},
		{"a prefix of the version", port.PromotionQuery{Prefix: "2."}, []string{"app/2.0@2m0s", "app/2.0@1m0s"}},
		{"a prefix of the stage", port.PromotionQuery{Prefix: "Q"}, []string{"app/2.0@2m0s", "app/1.0@1m0s"}},
		{"a prefix of the creator", port.PromotionQuery{Prefix: "al"}, []string{"app/1.0@4m0s", "app/2.0@2m0s"}},
		{"a prefix and a version", port.PromotionQuery{Prefix: "al", Version: "1.0"}, []string{"app/1.0@4m0s"}},
		{"a prefix in another case", port.PromotionQuery{Prefix: "q"}, []string{}},
		{"a prefix that is no pattern", port.PromotionQuery{Prefix: "%"}, []string{}},
		{"text inside a member is no prefix", port.PromotionQuery{Prefix: "lice"}, []string{}},
		{"one version", port.PromotionQuery{Version: "1.0"}, []string{"app/1.0@4m0s", "app/1.0@1m0s"}},
		{"one stage", port.PromotionQuery{Stage: "QA"}, []string{"app/2.0@2m0s", "app/1.0@1m0s"}},
		{"a version and a stage", port.PromotionQuery{Version: "2.0", Stage: "DEV"}, []string{"app/2.0@1m0s"}},
		{"nothing", port.PromotionQuery{Stage: "none"}, []string{}},
	} {
		got, total := list(tc.q)
		sameV2(t, tc.what, tc.want, got)
		if total != len(tc.want) {
			t.Fatalf("%s: total %d, want %d", tc.what, total, len(tc.want))
		}
	}
	got, total := list(port.PromotionQuery{Window: port.Window{Offset: 1, Limit: 2}})
	sameV2(t, "a window", []string{"app/2.0@2m0s", "app/1.0@1m0s"}, got)
	if total != 4 {
		t.Fatalf("a window's total %d, want 4", total)
	}
	full, _, err := ps.List(ctx, port.PromotionQuery{Repository: repo, Name: "app", Stage: "PROD", Window: everything})
	storekit.Must(t, err)
	sameV2(t, "a listed promotion", []model.Promotion{storekit.Get[model.Promotion](t)(ps.Get(ctx, v1, storekit.At(4)))}, full)

	for what, q := range map[string]port.PromotionQuery{
		"an unknown order":  {Repository: repo, Name: "app", OrderBy: "stage", Window: everything},
		"a version's order": {Repository: repo, Name: "app", OrderBy: port.OrderName, Window: everything},
		"no limit":          {Repository: repo, Name: "app"},
		"a negative offset": {Repository: repo, Name: "app", Window: port.Window{Offset: -1, Limit: 1}},
		"no name":           {Repository: repo, Window: everything},
		"no repository":     {Name: "app", Window: everything},
	} {
		if _, _, err := ps.List(ctx, q); !errors.Is(err, kernel.ErrInvalid) {
			t.Fatalf("List with %s: %v, want %v", what, err, kernel.ErrInvalid)
		}
	}
}

func testV2PromotedFiles(t *testing.T, s port.Store) {
	ctx := context.Background()
	ps := s.Promotions()
	k := v2Key("release-bundles-v2", "app", "1.0")
	storekit.Must(t, s.Versions().Create(ctx, fxVersion(k, 0)))
	first, second := fxPromotion(k, "QA", 1), fxPromotion(k, "PROD", 2)
	storekit.Must(t, ps.Create(ctx, first))
	storekit.Must(t, ps.Create(ctx, second))
	files := func(at time.Time, w port.Window) ([]model.PromotedFile, int) {
		t.Helper()
		got, total, err := ps.Files(ctx, k, at, w)
		storekit.Must(t, err)
		return got, total
	}
	got, total := files(first.Created, everything)
	if len(got) != 0 || total != 0 {
		t.Fatalf("a promotion without files lists %v, total %d", got, total)
	}

	// Files list by repository and then path.
	b := model.PromotedFile{Repository: "generic-qa", Path: "b.bin", SHA256: "bb", PackageType: "generic", Placed: true}
	a := model.PromotedFile{Repository: "generic-qa", Path: "a.bin", SHA256: "aa", PackageType: "generic"}
	d := model.PromotedFile{Repository: "docker-qa", Path: "z/manifest.json", SHA256: "dd", PackageType: "docker", Placed: true}
	storekit.Must(t, ps.AddFiles(ctx, k, first.Created, []model.PromotedFile{b}))
	storekit.Must(t, ps.AddFiles(ctx, k, first.Created.Add(200*time.Microsecond), []model.PromotedFile{a, d}))
	all := []model.PromotedFile{d, a, b}
	got, total = files(first.Created, everything)
	sameV2(t, "Files", all, got)
	if total != 3 {
		t.Fatalf("total %d, want 3", total)
	}
	got, total = files(first.Created, port.Window{Offset: 1, Limit: 1})
	sameV2(t, "a window", all[1:2], got)
	if total != 3 {
		t.Fatalf("a window's total %d, want 3", total)
	}

	// The same target belongs to another promotion too.
	storekit.Must(t, ps.AddFiles(ctx, k, second.Created, []model.PromotedFile{a}))
	got, _ = files(second.Created, everything)
	sameV2(t, "another promotion's files", []model.PromotedFile{a}, got)

	// A target recorded already, or given twice, adds nothing.
	fresh := model.PromotedFile{Repository: "generic-qa", Path: "fresh.bin", SHA256: "ee", PackageType: "generic"}
	storekit.WantErr(t, ps.AddFiles(ctx, k, first.Created, []model.PromotedFile{fresh, a}), kernel.ErrConflict)
	storekit.WantErr(t, ps.AddFiles(ctx, k, first.Created, []model.PromotedFile{fresh, fresh}), kernel.ErrConflict)
	got, _ = files(first.Created, everything)
	sameV2(t, "the files after refused writes", all, got)

	storekit.WantErr(t, ps.AddFiles(ctx, k, storekit.At(7), []model.PromotedFile{fresh}), kernel.ErrNotFound)
	_, _, err := ps.Files(ctx, k, storekit.At(7), everything)
	storekit.WantErr(t, err, kernel.ErrNotFound)
	_, _, err = ps.Files(ctx, k, first.Created, port.Window{})
	storekit.WantErr(t, err, kernel.ErrInvalid)

	// Update leaves the promotion's files.
	first.Status = model.PromotionFailed
	storekit.Must(t, ps.Update(ctx, first))
	got, _ = files(first.Created, everything)
	sameV2(t, "the files after Update", all, got)
}

func testV2Protecting(t *testing.T, s port.Store) {
	ctx := context.Background()
	ps := s.Promotions()
	const repo = "release-bundles-v2"
	app1, app2, base := v2Key(repo, "app", "1.0"), v2Key(repo, "app", "2.0"), v2Key("alpha-release-bundles-v2", "base", "1.0")
	for _, k := range []model.VersionKey{app1, app2, base} {
		storekit.Must(t, s.Versions().Create(ctx, fxVersion(k, 0)))
	}
	put := func(k model.VersionKey, i int, st model.PromotionStatus, files ...model.PromotedFile) model.Promotion {
		t.Helper()
		p := fxPromotion(k, "QA", i)
		p.Status = st
		storekit.Must(t, ps.Create(ctx, p))
		storekit.Must(t, ps.AddFiles(ctx, k, p.Created, files))
		return p.Normal()
	}
	at := func(repository, path string, placed bool) model.PromotedFile {
		return model.PromotedFile{Repository: repository, Path: path, SHA256: "aa", PackageType: "generic", Placed: placed}
	}
	// One path that four promotions have a file at: placed by one, found
	// there by the next, and by a failed and a started one of other
	// versions, one of another storing repository.
	placed := put(app1, 1, model.PromotionCompleted, at("generic-qa", "a.bin", true), at("generic-qa", "b.bin", true))
	found := put(app1, 3, model.PromotionCompleted, at("generic-qa", "a.bin", false))
	failed := put(app2, 2, model.PromotionFailed, at("generic-qa", "a.bin", true))
	started := put(base, 4, model.PromotionStarted, at("generic-qa", "a.bin", false))
	// The same path of another repository, and another path of the same.
	put(app2, 5, model.PromotionCompleted, at("generic-prod", "a.bin", true), at("generic-qa", "dir/a.bin", true))
	// A promotion with no file there.
	put(app2, 6, model.PromotionCompleted)

	protecting := func(repository, path string) []model.Promotion {
		t.Helper()
		return storekit.Get[[]model.Promotion](t)(ps.Protecting(ctx, repository, path))
	}
	sameV2(t, "Protecting, newest first, whatever the status and whoever placed the file",
		[]model.Promotion{started, found, failed, placed}, protecting("generic-qa", "a.bin"))
	sameV2(t, "Protecting a file one promotion placed", []model.Promotion{placed}, protecting("generic-qa", "b.bin"))
	for _, c := range [][2]string{
		{"generic-qa", "c.bin"},
		{"generic-dev", "a.bin"},
		{"generic-qa", "A.bin"},
		{"generic-qa", "dir"},
		{"generic-qa", "a.bin/"},
		{"generic-qa", ""},
	} {
		if got := protecting(c[0], c[1]); len(got) != 0 {
			t.Fatalf("Protecting(%q, %q) = %v, want none", c[0], c[1], got)
		}
	}

	// Two promotions of the same millisecond come in the order of their
	// versions.
	twin := put(app2, 3, model.PromotionCompleted, at("generic-qa", "a.bin", true))
	sameV2(t, "Protecting with a tie", []model.Promotion{started, found, twin, failed, placed}, protecting("generic-qa", "a.bin"))

	// A promotion protects while it stands: deleting it, or its version,
	// ends that.
	storekit.Must(t, ps.Delete(ctx, app1, found.Created))
	sameV2(t, "Protecting after a promotion is deleted",
		[]model.Promotion{started, twin, failed, placed}, protecting("generic-qa", "a.bin"))
	storekit.Must(t, s.Versions().Delete(ctx, app2))
	sameV2(t, "Protecting after a version is deleted", []model.Promotion{started, placed}, protecting("generic-qa", "a.bin"))
	if got := protecting("generic-prod", "a.bin"); len(got) != 0 {
		t.Fatalf("a deleted version's promotion still protects: %v", got)
	}
	// A status change does not.
	placed.Status = model.PromotionFailed
	storekit.Must(t, ps.Update(ctx, placed))
	sameV2(t, "Protecting after a status change", []model.Promotion{started, placed}, protecting("generic-qa", "a.bin"))
}

// testV2ProtectingBelow proves the read a folder delete asks: the first
// held file of a live promotion at or below a folder, path by path.
func testV2ProtectingBelow(t *testing.T, s port.Store) {
	ctx := context.Background()
	ps := s.Promotions()
	const repo = "release-bundles-v2"
	app1, app2 := v2Key(repo, "app", "1.0"), v2Key(repo, "app", "2.0")
	for _, k := range []model.VersionKey{app1, app2} {
		storekit.Must(t, s.Versions().Create(ctx, fxVersion(k, 0)))
	}
	put := func(k model.VersionKey, i int, st model.PromotionStatus, files ...model.PromotedFile) model.Promotion {
		t.Helper()
		p := fxPromotion(k, "QA", i)
		p.Status = st
		storekit.Must(t, ps.Create(ctx, p))
		storekit.Must(t, ps.AddFiles(ctx, k, p.Created, files))
		return p.Normal()
	}
	file := func(repository, path string) model.PromotedFile {
		return model.PromotedFile{Repository: repository, Path: path, SHA256: "aa", PackageType: "generic", Placed: true}
	}
	moved, overwritten := file("generic-qa", "dir/a.bin"), file("generic-qa", "dir/b.bin")
	moved.MovedBy, overwritten.Overwritten = storekit.At(9), true
	// The paths in one folder, by the kind of row: a move took the first,
	// a later promotion replaced the second, a failed and a moved
	// promotion list the third and fourth, and live promotions hold the
	// rest. "dirx/a.bin" and "dir.bin" share the folder's name as a prefix
	// and are not below it.
	put(app1, 1, model.PromotionCompleted, moved, overwritten, file("generic-qa", "dir/e.bin"), file("generic-qa", "dir/sub/f.bin"))
	put(app1, 2, model.PromotionFailed, file("generic-qa", "dir/c.bin"))
	put(app1, 3, model.PromotionMoved, file("generic-qa", "dir/d.bin"))
	put(app2, 4, model.PromotionStarted, file("generic-qa", "dir/e.bin"), file("generic-qa", "dirx/a.bin"), file("generic-qa", "dir.bin"))
	put(app2, 5, model.PromotionCompleted, file("generic-prod", "dir/a.bin"), file("generic-qa", "top.bin"))

	below := func(repository, folder, after string) string {
		t.Helper()
		pr, f, found, err := ps.ProtectingBelow(ctx, repository, folder, after)
		storekit.Must(t, err)
		if !found {
			return ""
		}
		return f.Repository + "/" + f.Path + " " + promotionIDs([]model.Promotion{pr})[0]
	}
	for _, c := range []struct{ name, repository, folder, after, want string }{
		{"the first held file of a live promotion, the newest that lists it", "generic-qa", "dir", "", "generic-qa/dir/e.bin app/2.0@4m0s"},
		{"after that path, the next", "generic-qa", "dir", "dir/e.bin", "generic-qa/dir/sub/f.bin app/1.0@1m0s"},
		{"after the last, none", "generic-qa", "dir", "dir/sub/f.bin", ""},
		{"a folder below", "generic-qa", "dir/sub", "", "generic-qa/dir/sub/f.bin app/1.0@1m0s"},
		{"the file itself", "generic-qa", "dir/e.bin", "", "generic-qa/dir/e.bin app/2.0@4m0s"},
		{"a name that only starts like the folder", "generic-qa", "dirx", "", "generic-qa/dirx/a.bin app/2.0@4m0s"},
		{"the root, in path order", "generic-qa", "", "", "generic-qa/dir.bin app/2.0@4m0s"},
		{"the root after a path", "generic-qa", "", "dirx/a.bin", "generic-qa/top.bin app/2.0@5m0s"},
		{"another repository", "generic-prod", "", "", "generic-prod/dir/a.bin app/2.0@5m0s"},
		{"a folder with only rows that hold nothing", "generic-qa", "dir/c.bin", "", ""},
		{"a folder no promotion lists", "generic-qa", "none", "", ""},
		{"a repository no promotion lists", "generic-dev", "", "", ""},
	} {
		if got := below(c.repository, c.folder, c.after); got != c.want {
			t.Fatalf("ProtectingBelow, %s = %q, want %q", c.name, got, c.want)
		}
	}
}

// testV2DropMoved proves that the rows one move marked go, of every
// promotion of the version, and no other row.
func testV2DropMoved(t *testing.T, s port.Store) {
	ctx := context.Background()
	ps := s.Promotions()
	const repo = "release-bundles-v2"
	app1, app2 := v2Key(repo, "app", "1.0"), v2Key(repo, "app", "2.0")
	for _, k := range []model.VersionKey{app1, app2} {
		storekit.Must(t, s.Versions().Create(ctx, fxVersion(k, 0)))
	}
	file := func(path string, movedBy time.Time) model.PromotedFile {
		f := model.PromotedFile{Repository: "generic-qa", Path: path, SHA256: "aa", PackageType: "generic", Placed: true}
		if !movedBy.IsZero() {
			f.MovedBy = model.Millis(movedBy)
		}
		return f
	}
	put := func(k model.VersionKey, i int, files ...model.PromotedFile) model.Promotion {
		t.Helper()
		p := fxPromotion(k, "QA", i)
		storekit.Must(t, ps.Create(ctx, p))
		storekit.Must(t, ps.AddFiles(ctx, k, p.Created, files))
		return p.Normal()
	}
	files := func(p model.Promotion) []model.PromotedFile {
		t.Helper()
		got, _, err := ps.Files(ctx, p.Key, p.Created, everything)
		storekit.Must(t, err)
		return got
	}
	by, otherMove := storekit.At(7), storekit.At(8)
	first := put(app1, 1, file("a.bin", by), file("b.bin", time.Time{}), file("c.bin", otherMove))
	second := put(app1, 2, file("d.bin", by))
	// Another version's row with the same mark is another move's.
	other := put(app2, 3, file("e.bin", by))

	storekit.Must(t, ps.DropMoved(ctx, app1, by))
	sameV2(t, "the rows another move took and the unmarked stay",
		[]model.PromotedFile{file("b.bin", time.Time{}), file("c.bin", otherMove)}, files(first))
	if got := files(second); len(got) != 0 {
		t.Fatalf("a promotion whose every row the move took keeps %v", got)
	}
	sameV2(t, "another version's rows stay", []model.PromotedFile{file("e.bin", by)}, files(other))
	// The records stay, and a second drop and a mark nobody carries change
	// nothing.
	storekit.Must(t, ps.DropMoved(ctx, app1, by))
	storekit.Must(t, ps.DropMoved(ctx, app1, storekit.At(99)))
	sameV2(t, "the rows after drops that find nothing",
		[]model.PromotedFile{file("b.bin", time.Time{}), file("c.bin", otherMove)}, files(first))
	if _, err := ps.Get(ctx, app1, second.Created); err != nil {
		t.Fatalf("the promotion whose rows went: %v", err)
	}
}

// testV2PromotionMarks proves the two marks a promoted file can carry, and
// what reads a path's promotions with their files.
func testV2PromotionMarks(t *testing.T, s port.Store) {
	ctx := context.Background()
	ps := s.Promotions()
	const repo = "release-bundles-v2"
	app1, app2 := v2Key(repo, "app", "1.0"), v2Key(repo, "app", "2.0")
	for _, k := range []model.VersionKey{app1, app2} {
		storekit.Must(t, s.Versions().Create(ctx, fxVersion(k, 0)))
	}
	put := func(k model.VersionKey, i int, files ...model.PromotedFile) model.Promotion {
		t.Helper()
		p := fxPromotion(k, "QA", i)
		storekit.Must(t, ps.Create(ctx, p))
		storekit.Must(t, ps.AddFiles(ctx, k, p.Created, files))
		return p.Normal()
	}
	file := func(path, sha string) model.PromotedFile {
		return model.PromotedFile{Repository: "generic-qa", Path: path, SHA256: sha, PackageType: "generic", Placed: true}
	}
	files := func(p model.Promotion) []model.PromotedFile {
		t.Helper()
		got, _, err := ps.Files(ctx, p.Key, p.Created, everything)
		storekit.Must(t, err)
		return got
	}
	at := func(path string) []model.PromotionFile {
		t.Helper()
		return storekit.Get[[]model.PromotionFile](t)(ps.At(ctx, "generic-qa", path))
	}
	protecting := func(path string) []string {
		t.Helper()
		return promotionIDs(storekit.Get[[]model.Promotion](t)(ps.Protecting(ctx, "generic-qa", path)))
	}

	first := put(app1, 1, file("a.bin", "aa"), file("b.bin", "bb"))
	second := put(app1, 2, file("a.bin", "aa"))
	other := put(app2, 3, file("a.bin", "cc"))
	empty := put(app2, 4)

	// A file added with its marks keeps them, the time to the millisecond.
	marked := file("m.bin", "mm")
	marked.MovedBy, marked.Overwritten = storekit.At(9), true
	storekit.Must(t, ps.AddFiles(ctx, app2, empty.Created, []model.PromotedFile{marked}))
	marked.MovedBy = model.Millis(marked.MovedBy)
	sameV2(t, "a file added with marks", []model.PromotedFile{marked}, files(empty))

	sameV2(t, "At, newest first, each promotion with its own file", []model.PromotionFile{
		{Promotion: other, File: file("a.bin", "cc")},
		{Promotion: second, File: file("a.bin", "aa")},
		{Promotion: first, File: file("a.bin", "aa")},
	}, at("a.bin"))
	if got := at("none.bin"); len(got) != 0 {
		t.Fatalf("At of a path no promotion lists = %v", got)
	}

	// MarkOverwritten marks every other promotion's file at the path and
	// leaves the promotion's own, the files at other paths and the records.
	storekit.Must(t, ps.MarkOverwritten(ctx, "generic-qa", "a.bin", other.Key, other.Created))
	overwritten := file("a.bin", "aa")
	overwritten.Overwritten = true
	sameV2(t, "At after MarkOverwritten", []model.PromotionFile{
		{Promotion: other, File: file("a.bin", "cc")},
		{Promotion: second, File: overwritten},
		{Promotion: first, File: overwritten},
	}, at("a.bin"))
	sameV2(t, "the other file of a promotion whose file was overwritten",
		[]model.PromotedFile{overwritten, file("b.bin", "bb")}, files(first))
	// A file that was overwritten is still listed for its path.
	sameV2(t, "Protecting after MarkOverwritten", []string{"app/2.0@3m0s", "app/1.0@2m0s", "app/1.0@1m0s"}, protecting("a.bin"))
	// A path nobody lists, and a second mark, change nothing.
	storekit.Must(t, ps.MarkOverwritten(ctx, "generic-qa", "none.bin", other.Key, other.Created))
	storekit.Must(t, ps.MarkOverwritten(ctx, "generic-qa", "a.bin", other.Key, other.Created))
	sameV2(t, "the promotion's own file after a second mark", []model.PromotedFile{file("a.bin", "cc")}, files(other))

	// MarkMoved marks every file of one promotion, to the millisecond, and
	// a file that a move took no longer counts for Protecting.
	storekit.Must(t, ps.MarkMoved(ctx, app1, first.Created, other.Created.Add(300*time.Microsecond)))
	movedA, movedB := overwritten, file("b.bin", "bb")
	movedA.MovedBy, movedB.MovedBy = other.Created, other.Created
	sameV2(t, "the files after MarkMoved", []model.PromotedFile{movedA, movedB}, files(first))
	sameV2(t, "Protecting after MarkMoved", []string{"app/2.0@3m0s", "app/1.0@2m0s"}, protecting("a.bin"))
	if got := protecting("b.bin"); len(got) != 0 {
		t.Fatalf("Protecting a moved file = %v, want none", got)
	}
	sameV2(t, "At still lists a moved file", []model.PromotionFile{{Promotion: first, File: movedB}}, at("b.bin"))
	// A later move does not take what an earlier one took.
	storekit.Must(t, ps.MarkMoved(ctx, app1, first.Created, storekit.At(8)))
	sameV2(t, "the files after a second MarkMoved", []model.PromotedFile{movedA, movedB}, files(first))
	// A file that a move took is not marked overwritten.
	storekit.Must(t, ps.MarkOverwritten(ctx, "generic-qa", "b.bin", other.Key, other.Created))
	sameV2(t, "a moved file after MarkOverwritten", []model.PromotedFile{movedA, movedB}, files(first))

	// DropFiles forgets a promotion's files and keeps its record.
	storekit.Must(t, ps.DropFiles(ctx, app1, second.Created))
	if got := files(second); len(got) != 0 {
		t.Fatalf("the files after DropFiles = %v", got)
	}
	sameV2(t, "the record after DropFiles", second, storekit.Get[model.Promotion](t)(ps.Get(ctx, app1, second.Created)))
	sameV2(t, "the other promotions' files after DropFiles", []model.PromotedFile{movedA, movedB}, files(first))
	storekit.Must(t, ps.DropFiles(ctx, app1, second.Created))

	storekit.WantErr(t, ps.DropFiles(ctx, app1, storekit.At(7)), kernel.ErrNotFound)
	storekit.WantErr(t, ps.MarkMoved(ctx, app1, storekit.At(7), storekit.At(8)), kernel.ErrNotFound)

	// A mark that fails with its transaction is not kept.
	err := s.Tx(ctx, func(ctx context.Context) error {
		storekit.Must(t, ps.MarkMoved(ctx, app2, other.Created, storekit.At(8)))
		storekit.Must(t, ps.MarkOverwritten(ctx, "generic-qa", "a.bin", app1, first.Created))
		return errRollback
	})
	storekit.WantErr(t, err, errRollback)
	sameV2(t, "the files after a failed transaction", []model.PromotedFile{file("a.bin", "cc")}, files(other))
}

func testV2ByStage(t *testing.T, s port.Store) {
	ctx := context.Background()
	ps := s.Promotions()
	const repo = "release-bundles-v2"
	app1, app2, base, alpha := v2Key(repo, "app", "1.0"), v2Key(repo, "app", "2.0"),
		v2Key(repo, "base", "1.0"), v2Key("alpha-release-bundles-v2", "app", "1.0")
	for _, k := range []model.VersionKey{app1, app2, base, alpha} {
		storekit.Must(t, s.Versions().Create(ctx, fxVersion(k, 0)))
	}
	put := func(k model.VersionKey, stage string, i int, st model.PromotionStatus) {
		t.Helper()
		p := fxPromotion(k, stage, i)
		p.Status = st
		storekit.Must(t, ps.Create(ctx, p))
	}
	// A version promoted to the stage twice, a failed promotion, two
	// versions promoted in the same millisecond, other stages and another
	// storing repository.
	put(app1, "QA", 1, model.PromotionCompleted)
	put(app1, "QA", 5, model.PromotionCompleted)
	put(app2, "QA", 3, model.PromotionFailed)
	put(base, "QA", 3, model.PromotionCompleted)
	put(app1, "PROD", 6, model.PromotionCompleted)
	put(app2, "qa", 7, model.PromotionCompleted)
	put(alpha, "QA", 8, model.PromotionCompleted)

	stage := func(repository, stage string, w port.Window) ([]string, int) {
		t.Helper()
		got, total, err := ps.ByStage(ctx, repository, stage, w)
		storekit.Must(t, err)
		return promotionIDs(got), total
	}
	all := []string{"app/1.0@5m0s", "app/2.0@3m0s", "base/1.0@3m0s", "app/1.0@1m0s"}
	got, total := stage(repo, "QA", everything)
	sameV2(t, "ByStage, newest first, every promotion", all, got)
	if total != 4 {
		t.Fatalf("total %d, want 4", total)
	}
	got, total = stage(repo, "QA", port.Window{Offset: 1, Limit: 2})
	sameV2(t, "a window", all[1:3], got)
	if total != 4 {
		t.Fatalf("a window's total %d, want 4", total)
	}
	got, _ = stage(repo, "PROD", everything)
	sameV2(t, "another stage", []string{"app/1.0@6m0s"}, got)
	got, _ = stage("alpha-release-bundles-v2", "QA", everything)
	sameV2(t, "another storing repository", []string{"app/1.0@8m0s"}, got)
	got, total = stage(repo, "STAGING", everything)
	if len(got) != 0 || total != 0 {
		t.Fatalf("a stage nothing was promoted to: %v, total %d", got, total)
	}
	full, _, err := ps.ByStage(ctx, repo, "PROD", everything)
	storekit.Must(t, err)
	sameV2(t, "a listed promotion", []model.Promotion{storekit.Get[model.Promotion](t)(ps.Get(ctx, app1, storekit.At(6)))}, full)
	_, _, err = ps.ByStage(ctx, repo, "QA", port.Window{})
	storekit.WantErr(t, err, kernel.ErrInvalid)
}

func testV2DeleteVersionCascades(t *testing.T, s port.Store) {
	ctx := context.Background()
	const repo = "release-bundles-v2"
	k, kept := v2Key(repo, "app", "1.0"), v2Key(repo, "app", "2.0")
	file := fxFile("generic", "a.bin", "aa", 0)
	target := model.PromotedFile{Repository: "generic-qa", Path: "a.bin", SHA256: "aa", PackageType: "generic", Placed: true}
	for _, key := range []model.VersionKey{k, kept} {
		storekit.Must(t, s.Versions().Create(ctx, fxVersion(key, 0)))
		storekit.Must(t, s.VersionFiles().Add(ctx, key, []model.VersionFile{file}))
		for i := 1; i <= 2; i++ {
			p := fxPromotion(key, "QA", i)
			storekit.Must(t, s.Promotions().Create(ctx, p))
			storekit.Must(t, s.Promotions().AddFiles(ctx, key, p.Created, []model.PromotedFile{target}))
		}
	}
	deleted := model.DeletedVersion{Version: fxVersion(k, 0), Files: []model.VersionFile{file}, DeletedBy: "alice", DeletedAt: storekit.At(9)}
	storekit.Must(t, s.DeletedVersions().Put(ctx, deleted))

	storekit.Must(t, s.Versions().Delete(ctx, k))

	_, err := s.Versions().Get(ctx, k)
	storekit.WantErr(t, err, kernel.ErrNotFound)
	_, _, err = s.VersionFiles().List(ctx, k, everything)
	storekit.WantErr(t, err, kernel.ErrNotFound)
	for i := 1; i <= 2; i++ {
		_, err = s.Promotions().Get(ctx, k, storekit.At(i))
		storekit.WantErr(t, err, kernel.ErrNotFound)
		_, _, err = s.Promotions().Files(ctx, k, storekit.At(i), everything)
		storekit.WantErr(t, err, kernel.ErrNotFound)
	}
	_, err = s.Promotions().Latest(ctx, k)
	storekit.WantErr(t, err, kernel.ErrNotFound)
	got, total, err := s.Promotions().List(ctx, port.PromotionQuery{Repository: repo, Name: "app", Window: everything})
	storekit.Must(t, err)
	sameV2(t, "the promotions left", []string{"app/2.0@2m0s", "app/2.0@1m0s"}, promotionIDs(got))
	if total != 2 {
		t.Fatalf("promotions left: total %d, want 2", total)
	}
	sameV2(t, "the versions that contain the file", []model.VersionKey{kept},
		storekit.Get[[]model.VersionKey](t)(s.VersionFiles().Containing(ctx, repo, "aa", "", "")))
	sameV2(t, "the promotions protecting the target", []string{"app/2.0@2m0s", "app/2.0@1m0s"},
		promotionIDs(storekit.Get[[]model.Promotion](t)(s.Promotions().Protecting(ctx, "generic-qa", "a.bin"))))

	// The rows went with the version: the same key starts empty.
	storekit.Must(t, s.Versions().Create(ctx, fxVersion(k, 3)))
	files, n, err := s.VersionFiles().List(ctx, k, everything)
	storekit.Must(t, err)
	if len(files) != 0 || n != 0 {
		t.Fatalf("a version created over a deleted one has files %v", files)
	}
	storekit.Must(t, s.Promotions().Create(ctx, fxPromotion(k, "QA", 1)))
	promoted, n, err := s.Promotions().Files(ctx, k, storekit.At(1), everything)
	storekit.Must(t, err)
	if len(promoted) != 0 || n != 0 {
		t.Fatalf("a promotion created over a deleted one has files %v", promoted)
	}

	// The other version is whole, and the deleted version's snapshot stays:
	// it is how the version comes back.
	sameV2(t, "the other version", fxVersion(kept, 0).Normal(), storekit.Get[model.Version](t)(s.Versions().Get(ctx, kept)))
	files, _, err = s.VersionFiles().List(ctx, kept, everything)
	storekit.Must(t, err)
	sameV2(t, "the other version's files", []model.VersionFile{file}, files)
	promoted, _, err = s.Promotions().Files(ctx, kept, storekit.At(2), everything)
	storekit.Must(t, err)
	sameV2(t, "the other version's promoted files", []model.PromotedFile{target}, promoted)
	sameV2(t, "the deleted version", deleted.Normal(), storekit.Get[model.DeletedVersion](t)(s.DeletedVersions().Get(ctx, k)))
}

func testV2DeletePromotionKeepsVersion(t *testing.T, s port.Store) {
	ctx := context.Background()
	ps := s.Promotions()
	k := v2Key("release-bundles-v2", "app", "1.0")
	v := fxVersion(k, 0)
	v.CurrentStage, v.CurrentPromotion, v.ReleaseStatus = "PROD", storekit.At(2), model.Released
	storekit.Must(t, s.Versions().Create(ctx, v))
	file := fxFile("generic", "a.bin", "aa", 0)
	storekit.Must(t, s.VersionFiles().Add(ctx, k, []model.VersionFile{file}))
	first, second := fxPromotion(k, "QA", 1), fxPromotion(k, "PROD", 2)
	qa := model.PromotedFile{Repository: "generic-qa", Path: "a.bin", SHA256: "aa", PackageType: "generic", Placed: true}
	prod := model.PromotedFile{Repository: "generic-prod", Path: "a.bin", SHA256: "aa", PackageType: "generic", Placed: true}
	storekit.Must(t, ps.Create(ctx, first))
	storekit.Must(t, ps.AddFiles(ctx, k, first.Created, []model.PromotedFile{qa}))
	storekit.Must(t, ps.Create(ctx, second))
	storekit.Must(t, ps.AddFiles(ctx, k, second.Created, []model.PromotedFile{prod}))

	storekit.Must(t, ps.Delete(ctx, k, second.Created))

	_, err := ps.Get(ctx, k, second.Created)
	storekit.WantErr(t, err, kernel.ErrNotFound)
	_, _, err = ps.Files(ctx, k, second.Created, everything)
	storekit.WantErr(t, err, kernel.ErrNotFound)
	if got := storekit.Get[[]model.Promotion](t)(ps.Protecting(ctx, "generic-prod", "a.bin")); len(got) != 0 {
		t.Fatalf("a deleted promotion still protects: %v", got)
	}

	// The version is as it was, the stage and time of the deleted promotion
	// included: no store derives them, the lifecycle service rewrites them.
	sameV2(t, "the version", v.Normal(), storekit.Get[model.Version](t)(s.Versions().Get(ctx, k)))
	files, total, err := s.VersionFiles().List(ctx, k, everything)
	storekit.Must(t, err)
	sameV2(t, "the version's files", []model.VersionFile{file}, files)
	if total != 1 {
		t.Fatalf("files: total %d, want 1", total)
	}
	// The other promotion is whole.
	sameV2(t, "the other promotion", first.Normal(), storekit.Get[model.Promotion](t)(ps.Get(ctx, k, first.Created)))
	sameV2(t, "Latest", first.Normal(), storekit.Get[model.Promotion](t)(ps.Latest(ctx, k)))
	promoted, _, err := ps.Files(ctx, k, first.Created, everything)
	storekit.Must(t, err)
	sameV2(t, "the other promotion's files", []model.PromotedFile{qa}, promoted)

	// The rows went with the promotion: the same address starts empty.
	storekit.Must(t, ps.Create(ctx, second))
	promoted, total, err = ps.Files(ctx, k, second.Created, everything)
	storekit.Must(t, err)
	if len(promoted) != 0 || total != 0 {
		t.Fatalf("a promotion created over a deleted one has files %v", promoted)
	}
}

func testV2DeletedVersions(t *testing.T, s port.Store) {
	ctx := context.Background()
	ds := s.DeletedVersions()
	const repo = "release-bundles-v2"
	put := func(repository, name, version string, i int) model.DeletedVersion {
		t.Helper()
		k := v2Key(repository, name, version)
		v := fxVersion(k, i)
		v.CurrentStage, v.CurrentPromotion, v.ReleaseStatus = "PROD", storekit.At(i+2), model.Released
		d := model.DeletedVersion{
			Version: v, DeletedBy: "alice", DeletedAt: storekit.At(10 + i),
			Files:              []model.VersionFile{fxFile("generic", "b.bin", "bb", 0), fxFile("generic", "a.bin", "aa", 1)},
			ManifestProperties: []model.Property{{Key: "team", Values: []string{"core", "web"}}, {Key: "env", Values: []string{"prod"}}},
			// One entry for each hold: content two files share is there twice.
			Held: []string{"bb", "aa", "aa", "ee"},
		}
		storekit.Must(t, ds.Put(ctx, d))
		return d.Normal()
	}
	// A deleted version needs no version row, and none is made.
	a1 := put(repo, "app", "1.0", 3)
	a2 := put(repo, "app", "2.0", 1)
	b1 := put(repo, "base", "1.0", 2)
	// Deleted in the same millisecond as base 1.0.
	b0 := put(repo, "base", "0.9", 2)
	put("alpha-release-bundles-v2", "app", "1.0", 9)
	_, err := s.Versions().Get(ctx, a1.Version.Key)
	storekit.WantErr(t, err, kernel.ErrNotFound)

	got := storekit.Get[model.DeletedVersion](t)(ds.Get(ctx, a1.Version.Key))
	sameV2(t, "Get", a1, got)
	if got.DeletedAt.Nanosecond()%int(time.Millisecond) != 0 || got.DeletedAt.Location() != time.UTC ||
		got.Version.Created.Location() != time.UTC {
		t.Fatalf("DeletedAt = %v, Created = %v, want UTC to the millisecond", got.DeletedAt, got.Version.Created)
	}

	list := func(orderBy string, asc bool, w port.Window) ([]model.DeletedVersion, int) {
		t.Helper()
		got, total, err := ds.List(ctx, repo, orderBy, asc, w)
		storekit.Must(t, err)
		return got, total
	}
	for _, tc := range []struct {
		what, orderBy string
		asc           bool
		want          []model.DeletedVersion
	}{
		{"the default order, the newest delete first", "", false, []model.DeletedVersion{a1, b0, b1, a2}},
		{"deleted", port.OrderDeleted, false, []model.DeletedVersion{a1, b0, b1, a2}},
		{"deleted ascending", port.OrderDeleted, true, []model.DeletedVersion{a2, b0, b1, a1}},
		{"name", port.OrderName, false, []model.DeletedVersion{b0, b1, a1, a2}},
		{"name ascending", port.OrderName, true, []model.DeletedVersion{a1, a2, b0, b1}},
		{"version", port.OrderVersion, false, []model.DeletedVersion{a2, a1, b1, b0}},
		{"version ascending", port.OrderVersion, true, []model.DeletedVersion{b0, a1, b1, a2}},
	} {
		got, total := list(tc.orderBy, tc.asc, everything)
		sameV2(t, tc.what, tc.want, got)
		if total != 4 {
			t.Fatalf("%s: total %d, want 4", tc.what, total)
		}
	}
	page, total := list("", false, port.Window{Offset: 1, Limit: 2})
	sameV2(t, "a window", []model.DeletedVersion{b0, b1}, page)
	if total != 4 {
		t.Fatalf("a window's total %d, want 4", total)
	}
	page, total = list("", false, port.Window{Offset: 8, Limit: 2})
	if len(page) != 0 || total != 4 {
		t.Fatalf("a window past the end: %v, total %d", page, total)
	}
	none, total, err := ds.List(ctx, "none", "", false, everything)
	storekit.Must(t, err)
	if len(none) != 0 || total != 0 {
		t.Fatalf("a repository without deleted versions: %v, total %d", none, total)
	}
	for _, orderBy := range []string{"size", port.OrderCreated, "deleted_ms"} {
		_, _, err = ds.List(ctx, repo, orderBy, false, everything)
		storekit.WantErr(t, err, kernel.ErrInvalid)
	}
	_, _, err = ds.List(ctx, repo, "", false, port.Window{})
	storekit.WantErr(t, err, kernel.ErrInvalid)

	// Before: every repository's entries deleted at or before the time, the
	// oldest first and then by key.
	alpha := storekit.Get[model.DeletedVersion](t)(ds.Get(ctx, v2Key("alpha-release-bundles-v2", "app", "1.0")))
	for _, tc := range []struct {
		what  string
		at    time.Time
		limit int
		want  []model.DeletedVersion
	}{
		{"before the first delete", storekit.At(10), 10, nil},
		{"at a delete's own millisecond", storekit.At(12), 10, []model.DeletedVersion{a2, b0, b1}},
		{"a limit", storekit.At(12), 2, []model.DeletedVersion{a2, b0}},
		{"after every delete", storekit.At(30), 10, []model.DeletedVersion{a2, b0, b1, a1, alpha}},
	} {
		got, err := ds.Before(ctx, tc.at, tc.limit)
		storekit.Must(t, err)
		if len(got) != len(tc.want) {
			t.Fatalf("Before, %s: %d entries, want %d", tc.what, len(got), len(tc.want))
		}
		if len(tc.want) > 0 {
			sameV2(t, "Before, "+tc.what, tc.want, got)
		}
	}
	_, err = ds.Before(ctx, storekit.At(30), 0)
	storekit.WantErr(t, err, kernel.ErrInvalid)

	// Put replaces an older entry of the key.
	again := a1
	again.Version.Tag, again.Files, again.DeletedBy, again.DeletedAt = "second", nil, "bob", model.Millis(storekit.At(40))
	again.ManifestProperties, again.Held = nil, nil
	storekit.Must(t, ds.Put(ctx, again))
	sameV2(t, "Get after a second Put", again, storekit.Get[model.DeletedVersion](t)(ds.Get(ctx, a1.Version.Key)))
	if _, total = list("", false, everything); total != 4 {
		t.Fatalf("a second Put of a key added an entry: total %d", total)
	}

	storekit.Must(t, ds.Remove(ctx, a1.Version.Key))
	_, err = ds.Get(ctx, a1.Version.Key)
	storekit.WantErr(t, err, kernel.ErrNotFound)
	storekit.WantErr(t, ds.Remove(ctx, a1.Version.Key), kernel.ErrNotFound)
	if _, total = list("", false, everything); total != 3 {
		t.Fatalf("after Remove: total %d, want 3", total)
	}
	_, err = ds.Get(ctx, v2Key(repo, "App", "1.0"))
	storekit.WantErr(t, err, kernel.ErrNotFound)
}

// SetProject moves every version of one repository to a project, or out of
// any, and changes nothing else.
func testV2SetProject(t *testing.T, s port.Store) {
	ctx := context.Background()
	const repo, other = "alpha-release-bundles-v2", "release-bundles-v2"
	keys := []model.VersionKey{v2Key(repo, "app", "1.0"), v2Key(repo, "base", "2.0"), v2Key(other, "app", "1.0")}
	want := make([]model.Version, len(keys))
	for i, k := range keys {
		want[i] = fxVersion(k, i).Normal()
		want[i].ProjectKey = "alpha"
		storekit.Must(t, s.Versions().Create(ctx, want[i]))
	}
	for _, project := range []string{"beta", ""} {
		storekit.Must(t, s.Versions().SetProject(ctx, repo, project))
		want[0].ProjectKey, want[1].ProjectKey = project, project
		for i, k := range keys {
			sameV2(t, "the version "+k.String(), want[i], storekit.Get[model.Version](t)(s.Versions().Get(ctx, k)))
		}
	}
	storekit.Must(t, s.Versions().SetProject(ctx, "none", "beta"))
}

// ForgetRepository removes everything of one repository, live and deleted,
// and nothing of another; a repository that has nothing is no error.
func testV2ForgetRepository(t *testing.T, s port.Store) {
	ctx := context.Background()
	const repo, other = "release-bundles-v2", "alpha-release-bundles-v2"
	file := fxFile("generic", "a.bin", "aa", 0)
	target := model.PromotedFile{Repository: "generic-qa", Path: "a.bin", SHA256: "aa", PackageType: "generic", Placed: true}
	keys := []model.VersionKey{v2Key(repo, "app", "1.0"), v2Key(repo, "base", "2.0"), v2Key(other, "app", "1.0")}
	for i, k := range keys {
		storekit.Must(t, s.Versions().Create(ctx, fxVersion(k, i)))
		storekit.Must(t, s.VersionFiles().Add(ctx, k, []model.VersionFile{file}))
		p := fxPromotion(k, "QA", 1)
		storekit.Must(t, s.Promotions().Create(ctx, p))
		storekit.Must(t, s.Promotions().AddFiles(ctx, k, p.Created, []model.PromotedFile{target}))
		gone := v2Key(k.Repository, k.Name, "0.1")
		storekit.Must(t, s.DeletedVersions().Put(ctx, model.DeletedVersion{
			Version: fxVersion(gone, i), Files: []model.VersionFile{file}, DeletedAt: storekit.At(20 + i), Held: []string{"aa"},
		}))
	}

	storekit.Must(t, s.Versions().ForgetRepository(ctx, repo))
	storekit.Must(t, s.DeletedVersions().ForgetRepository(ctx, repo))

	for _, k := range keys[:2] {
		_, err := s.Versions().Get(ctx, k)
		storekit.WantErr(t, err, kernel.ErrNotFound)
		_, _, err = s.VersionFiles().List(ctx, k, everything)
		storekit.WantErr(t, err, kernel.ErrNotFound)
		_, err = s.Promotions().Get(ctx, k, storekit.At(1))
		storekit.WantErr(t, err, kernel.ErrNotFound)
		_, _, err = s.Promotions().Files(ctx, k, storekit.At(1), everything)
		storekit.WantErr(t, err, kernel.ErrNotFound)
		_, err = s.DeletedVersions().Get(ctx, v2Key(k.Repository, k.Name, "0.1"))
		storekit.WantErr(t, err, kernel.ErrNotFound)
	}
	versions, total, err := s.Versions().List(ctx, port.VersionQuery{Repository: repo, Window: everything})
	storekit.Must(t, err)
	if len(versions) != 0 || total != 0 {
		t.Fatalf("versions left in the repository: %v", versionKeys(versions))
	}
	deleted, total, err := s.DeletedVersions().List(ctx, repo, "", false, everything)
	storekit.Must(t, err)
	if len(deleted) != 0 || total != 0 {
		t.Fatalf("deleted versions left in the repository: %d", total)
	}
	// Only the other repository's promotion still protects the target.
	sameV2(t, "the promotions protecting the target", []string{"app/1.0@1m0s"},
		promotionIDs(storekit.Get[[]model.Promotion](t)(s.Promotions().Protecting(ctx, "generic-qa", "a.bin"))))
	if got := storekit.Get[[]model.VersionKey](t)(s.VersionFiles().Containing(ctx, repo, "aa", "", "")); len(got) != 0 {
		t.Fatalf("versions of the repository still contain the file: %v", got)
	}

	// The other repository is whole.
	kept := keys[2]
	sameV2(t, "the other repository's version", fxVersion(kept, 2).Normal(), storekit.Get[model.Version](t)(s.Versions().Get(ctx, kept)))
	files, _, err := s.VersionFiles().List(ctx, kept, everything)
	storekit.Must(t, err)
	sameV2(t, "the other repository's files", []model.VersionFile{file}, files)
	promoted, _, err := s.Promotions().Files(ctx, kept, storekit.At(1), everything)
	storekit.Must(t, err)
	sameV2(t, "the other repository's promoted files", []model.PromotedFile{target}, promoted)
	sameV2(t, "the holds of the other repository's deleted version", []string{"aa"},
		storekit.Get[model.DeletedVersion](t)(s.DeletedVersions().Get(ctx, v2Key(other, "app", "0.1"))).Held)

	// Again, and for a repository that never had anything.
	storekit.Must(t, s.Versions().ForgetRepository(ctx, repo))
	storekit.Must(t, s.DeletedVersions().ForgetRepository(ctx, repo))
	storekit.Must(t, s.Versions().ForgetRepository(ctx, "none"))
	storekit.Must(t, s.DeletedVersions().ForgetRepository(ctx, "none"))
	// The key starts empty.
	storekit.Must(t, s.Versions().Create(ctx, fxVersion(keys[0], 5)))
	files, n, err := s.VersionFiles().List(ctx, keys[0], everything)
	storekit.Must(t, err)
	if len(files) != 0 || n != 0 {
		t.Fatalf("a version created in a forgotten repository has files %v", files)
	}
}

// Every v2 store joins the transaction in ctx: what a failed transaction
// wrote through each is gone, and what a committed one wrote is there.
func testV2Transactions(t *testing.T, s port.Store) {
	ctx := context.Background()
	k, kept := v2Key("release-bundles-v2", "app", "1.0"), v2Key("release-bundles-v2", "app", "0.9")
	file := fxFile("generic", "a.bin", "aa", 0)
	target := model.PromotedFile{Repository: "generic-qa", Path: "a.bin", SHA256: "aa", PackageType: "generic", Placed: true}
	storekit.Must(t, s.Versions().Create(ctx, fxVersion(kept, 0)))
	storekit.Must(t, s.DeletedVersions().Put(ctx, model.DeletedVersion{Version: fxVersion(kept, 0), DeletedAt: storekit.At(1)}))
	write := func(ctx context.Context) {
		t.Helper()
		storekit.Must(t, s.Versions().LockName(ctx, k.Repository, k.Name))
		storekit.Must(t, s.Versions().Create(ctx, fxVersion(k, 0)))
		storekit.Must(t, s.VersionFiles().Add(ctx, k, []model.VersionFile{file}))
		p := fxPromotion(k, "QA", 1)
		storekit.Must(t, s.Promotions().Create(ctx, p))
		storekit.Must(t, s.Promotions().AddFiles(ctx, k, p.Created, []model.PromotedFile{target}))
		storekit.Must(t, s.DeletedVersions().Put(ctx, model.DeletedVersion{Version: fxVersion(k, 0), DeletedAt: storekit.At(2)}))
		storekit.Must(t, s.Versions().Delete(ctx, kept))
		storekit.Must(t, s.DeletedVersions().Remove(ctx, kept))
		// The transaction reads its own writes.
		if _, err := s.Versions().Get(ctx, k); err != nil {
			t.Fatalf("a transaction does not see its version: %v", err)
		}
	}

	err := s.Tx(ctx, func(ctx context.Context) error {
		write(ctx)
		return errRolledBack
	})
	storekit.WantErr(t, err, errRolledBack)
	_, err = s.Versions().Get(ctx, k)
	storekit.WantErr(t, err, kernel.ErrNotFound)
	_, err = s.Promotions().Get(ctx, k, storekit.At(1))
	storekit.WantErr(t, err, kernel.ErrNotFound)
	_, err = s.DeletedVersions().Get(ctx, k)
	storekit.WantErr(t, err, kernel.ErrNotFound)
	if got := storekit.Get[[]model.VersionKey](t)(s.VersionFiles().Containing(ctx, "", "aa", "", "")); len(got) != 0 {
		t.Fatalf("files of a failed transaction stay: %v", got)
	}
	if got := storekit.Get[[]model.Promotion](t)(s.Promotions().Protecting(ctx, "generic-qa", "a.bin")); len(got) != 0 {
		t.Fatalf("promoted files of a failed transaction stay: %v", got)
	}
	storekit.Get[model.Version](t)(s.Versions().Get(ctx, kept))
	storekit.Get[model.DeletedVersion](t)(s.DeletedVersions().Get(ctx, kept))

	storekit.Must(t, s.Tx(ctx, func(ctx context.Context) error {
		write(ctx)
		return nil
	}))
	sameV2(t, "the committed version", fxVersion(k, 0).Normal(), storekit.Get[model.Version](t)(s.Versions().Get(ctx, k)))
	sameV2(t, "the committed files", []model.VersionKey{k},
		storekit.Get[[]model.VersionKey](t)(s.VersionFiles().Containing(ctx, "", "aa", "", "")))
	sameV2(t, "the committed promotion", []string{"app/1.0@1m0s"},
		promotionIDs(storekit.Get[[]model.Promotion](t)(s.Promotions().Protecting(ctx, "generic-qa", "a.bin"))))
	_, err = s.Versions().Get(ctx, kept)
	storekit.WantErr(t, err, kernel.ErrNotFound)
	_, err = s.DeletedVersions().Get(ctx, kept)
	storekit.WantErr(t, err, kernel.ErrNotFound)
	storekit.Get[model.DeletedVersion](t)(s.DeletedVersions().Get(ctx, k))
}

// testV2VersionFilters: the filters and the order the reads of RB-04 add to
// a version list. A tag pattern is a tag or the start of one before "*",
// and never matches a version without a tag; Prefix is the start
// of the version or of the creator, with regard to case, and its "_" and
// "%" are themselves; the semantic order puts the versions that are not semantic
// ones last in both directions; and Allowed is applied before the list is
// counted and its window cut.
func testV2VersionFilters(t *testing.T, s port.Store) {
	ctx := context.Background()
	vs := s.Versions()
	const repo = "release-bundles-v2"
	put := func(i int, version, tag, by string, release model.ReleaseStatus) model.VersionKey {
		t.Helper()
		v := fxVersion(v2Key(repo, "app", version), i)
		v.Tag, v.CreatedBy, v.ReleaseStatus = tag, by, release
		storekit.Must(t, vs.Create(ctx, v))
		return v.Key
	}
	v1 := put(1, "1.0.0", "", "alice", model.PreRelease)
	v2 := put(2, "1.0.0-rc.1", "rc-1", "Bob", model.PreRelease)
	v3 := put(3, "1.10.0", "rc-2", "carol", model.Released)
	v4 := put(4, "1.2.0", "nightly", "carol", model.Released)
	v5 := put(5, "build_7", "rc", "dave", model.PreRelease)
	v6 := put(6, "2024.01", "", "dave", "")
	only := func(versions ...string) func(model.VersionKey) bool {
		return func(k model.VersionKey) bool {
			for _, v := range versions {
				if k.Version == v {
					return true
				}
			}
			return false
		}
	}
	keys := func(ks ...model.VersionKey) []model.VersionKey { return ks }
	for _, tc := range []struct {
		what string
		q    port.VersionQuery
		want []model.VersionKey
		// total is the whole list's count when a window cuts it.
		total int
	}{
		{"a tag", port.VersionQuery{Tags: []string{"rc"}}, keys(v5), 0},
		{"the start of a tag", port.VersionQuery{Tags: []string{"rc*"}}, keys(v5, v3, v2), 0},
		{"any tag", port.VersionQuery{Tags: []string{"*"}}, keys(v5, v4, v3, v2), 0},
		{"two tags", port.VersionQuery{Tags: []string{"nightly", "rc-1"}}, keys(v4, v2), 0},
		{"a start no tag has", port.VersionQuery{Tags: []string{"none*"}}, nil, 0},
		{"a release status", port.VersionQuery{ReleaseStatuses: []model.ReleaseStatus{model.Released}}, keys(v4, v3), 0},
		{
			"two release statuses",
			port.VersionQuery{ReleaseStatuses: []model.ReleaseStatus{model.Released, model.PreRelease}},
			keys(v5, v4, v3, v2, v1), 0,
		},
		{"the start of several versions", port.VersionQuery{Prefix: "1.0"}, keys(v2, v1), 0},
		{"text inside a version", port.VersionQuery{Prefix: "rc"}, nil, 0},
		{"the start of a version, in another case", port.VersionQuery{Prefix: "BUILD"}, nil, 0},
		{"the start of a creator", port.VersionQuery{Prefix: "Bo"}, keys(v2), 0},
		{"the start of a creator, in another case", port.VersionQuery{Prefix: "bo"}, nil, 0},
		{"the start of a version and of a creator", port.VersionQuery{Prefix: "d"}, keys(v6, v5), 0},
		{"an underscore is itself", port.VersionQuery{Prefix: "build_"}, keys(v5), 0},
		{"an underscore is no wildcard", port.VersionQuery{Prefix: "1_0"}, nil, 0},
		{"a percent sign is itself", port.VersionQuery{Prefix: "%"}, nil, 0},
		{"semantic order", port.VersionQuery{OrderBy: port.OrderSemver}, keys(v3, v4, v1, v2, v5, v6), 0},
		{"semantic order ascending", port.VersionQuery{OrderBy: port.OrderSemver, Asc: true}, keys(v2, v1, v4, v3, v6, v5), 0},
		{
			"a window of the semantic order",
			port.VersionQuery{OrderBy: port.OrderSemver, Window: port.Window{Offset: 1, Limit: 2}},
			keys(v4, v1), 6,
		},
		{"allowed versions", port.VersionQuery{Allowed: only("1.0.0", "1.10.0")}, keys(v3, v1), 0},
		{
			"a window of the allowed versions",
			port.VersionQuery{Allowed: only("1.0.0", "1.10.0"), Window: port.Window{Offset: 1, Limit: 5}},
			keys(v1), 2,
		},
		{
			"a window past the allowed versions",
			port.VersionQuery{Allowed: only("1.0.0", "1.10.0"), Window: port.Window{Offset: 2, Limit: 5}},
			nil, 2,
		},
		{
			"allowed versions in the semantic order",
			port.VersionQuery{Allowed: only("1.0.0", "build_7", "1.10.0"), OrderBy: port.OrderSemver},
			keys(v3, v1, v5), 0,
		},
		{"allowed versions with a filter", port.VersionQuery{Allowed: only("1.0.0", "1.10.0"), Tags: []string{"rc*"}}, keys(v3), 0},
		{"nothing allowed", port.VersionQuery{Allowed: only()}, nil, 0},
	} {
		tc.q.Repository = repo
		if tc.q.Limit == 0 {
			tc.q.Window = everything
		}
		if tc.total == 0 {
			tc.total = len(tc.want)
		}
		got, total, err := vs.List(ctx, tc.q)
		storekit.Must(t, err)
		sameV2(t, tc.what, tc.want, versionKeys(got))
		if total != tc.total {
			t.Fatalf("%s: total %d, want %d", tc.what, total, tc.total)
		}
	}
	// The list returns whole versions on the path that applies Allowed too.
	full, _, err := vs.List(ctx, port.VersionQuery{Repository: repo, Allowed: only("1.2.0"), Window: everything})
	storekit.Must(t, err)
	sameV2(t, "an allowed version", []model.Version{storekit.Get[model.Version](t)(vs.Get(ctx, v4))}, full)
}

// testV2Groups: one entry per name with the count of its versions in any
// status and its latest version's fields, the greater version winning among
// versions created in the same millisecond; the orders, the name filter and
// the predicate; and the event ranges, which keep a name when one of its
// versions has the event in the range and never change its summary.
func testV2Groups(t *testing.T, s port.Store) {
	ctx := context.Background()
	vs := s.Versions()
	const repo = "release-bundles-v2"
	put := func(repository, name, version string, i int, edit func(*model.Version)) {
		t.Helper()
		v := fxVersion(v2Key(repository, name, version), i)
		if edit != nil {
			edit(&v)
		}
		storekit.Must(t, vs.Create(ctx, v))
	}
	put(repo, "app", "1.0", 1, nil)
	put(repo, "app", "2.0", 5, func(v *model.Version) { v.Status, v.ServiceID = model.VersionDraft, "jfrt@02" })
	put(repo, "base", "0.9", 3, func(v *model.Version) {
		v.Created = v.Created.Add(300 * time.Microsecond)
		v.Status = model.VersionFailed
	})
	put(repo, "base", "1.0", 3, nil)
	put(repo, "Core", "1", 2, func(v *model.Version) { v.CurrentStage, v.CurrentPromotion = "QA", storekit.At(20) })
	put("alpha-release-bundles-v2", "zed", "1", 9, nil)

	names := func(q port.GroupQuery) ([]string, int) {
		t.Helper()
		if q.Repository == "" {
			q.Repository = repo
		}
		if q.Limit == 0 {
			q.Window = everything
		}
		got, total, err := vs.Groups(ctx, q)
		storekit.Must(t, err)
		out := make([]string, 0, len(got))
		for _, g := range got {
			out = append(out, g.Name)
		}
		return out, total
	}
	notApp := func(name string) bool { return name != "app" }
	for _, tc := range []struct {
		what  string
		q     port.GroupQuery
		want  []string
		total int
	}{
		{"the default order, the latest creation first", port.GroupQuery{}, []string{"app", "base", "Core"}, 3},
		{"created ascending", port.GroupQuery{OrderBy: port.OrderCreated, Asc: true}, []string{"Core", "base", "app"}, 3},
		{"name", port.GroupQuery{OrderBy: port.OrderName}, []string{"base", "app", "Core"}, 3},
		{"name ascending", port.GroupQuery{OrderBy: port.OrderName, Asc: true}, []string{"Core", "app", "base"}, 3},
		{"latest version", port.GroupQuery{OrderBy: port.OrderLatestVersion}, []string{"app", "base", "Core"}, 3},
		{"latest version ascending", port.GroupQuery{OrderBy: port.OrderLatestVersion, Asc: true}, []string{"Core", "base", "app"}, 3},
		{"the start of a name", port.GroupQuery{Prefix: "Co"}, []string{"Core"}, 1},
		{"the start of a name, in another case", port.GroupQuery{Prefix: "co"}, nil, 0},
		{"text inside a name", port.GroupQuery{Prefix: "pp"}, nil, 0},
		{"allowed names", port.GroupQuery{Allowed: notApp}, []string{"base", "Core"}, 2},
		{"a window of the allowed names", port.GroupQuery{Allowed: notApp, Window: port.Window{Offset: 1, Limit: 1}}, []string{"Core"}, 2},
		{"a window past the allowed names", port.GroupQuery{Allowed: notApp, Window: port.Window{Offset: 2, Limit: 1}}, nil, 2},
		{
			"created in a range, its ends included",
			port.GroupQuery{Event: port.EventCreated, From: storekit.At(3), To: storekit.At(5)},
			[]string{"app", "base"},
			2,
		},
		{"created up to a time", port.GroupQuery{Event: port.EventCreated, To: storekit.At(2)}, []string{"app", "Core"}, 2},
		{"a range without an event is of the creation", port.GroupQuery{From: storekit.At(4)}, []string{"app"}, 1},
		{"updated in a range", port.GroupQuery{Event: port.EventUpdated, From: storekit.At(6), To: storekit.At(6)}, []string{"app"}, 1},
		{"finalized in a range", port.GroupQuery{Event: port.EventFinalized, From: storekit.At(6), To: storekit.At(6)}, []string{"app"}, 1},
		{"promoted at any time", port.GroupQuery{Event: port.EventPromoted}, []string{"Core"}, 1},
		{"promoted up to a time", port.GroupQuery{Event: port.EventPromoted, To: storekit.At(20)}, []string{"Core"}, 1},
		{"promoted after its promotion", port.GroupQuery{Event: port.EventPromoted, From: storekit.At(21)}, nil, 0},
		{"distributed", port.GroupQuery{Event: port.EventDistributed}, nil, 0},
		{"another repository", port.GroupQuery{Repository: "alpha-release-bundles-v2"}, []string{"zed"}, 1},
		{"an empty repository", port.GroupQuery{Repository: "none"}, nil, 0},
	} {
		got, total := names(tc.q)
		sameV2(t, tc.what, tc.want, got)
		if total != tc.total {
			t.Fatalf("%s: total %d, want %d", tc.what, total, tc.total)
		}
	}

	// A summary is of every version of its name, whatever the range kept.
	got, _, err := vs.Groups(ctx, port.GroupQuery{
		Repository: repo, Event: port.EventCreated, To: storekit.At(3), OrderBy: port.OrderName, Asc: true, Window: everything,
	})
	storekit.Must(t, err)
	sameV2(t, "the summaries", []model.VersionGroup{
		{Name: "Core", LatestVersion: "1", Created: model.Millis(storekit.At(2)), ServiceID: "jfrt@01", Versions: 1},
		{Name: "app", LatestVersion: "2.0", Created: model.Millis(storekit.At(5)), Draft: true, ServiceID: "jfrt@02", Versions: 2},
		{Name: "base", LatestVersion: "1.0", Created: model.Millis(storekit.At(3)), ServiceID: "jfrt@01", Versions: 2},
	}, got)

	for what, q := range map[string]port.GroupQuery{
		"no repository":     {Window: everything},
		"an unknown order":  {Repository: repo, OrderBy: "size", Window: everything},
		"a version's order": {Repository: repo, OrderBy: port.OrderCreatedBy, Window: everything},
		"an unknown event":  {Repository: repo, Event: "DELETED", Window: everything},
		"no limit":          {Repository: repo},
		"a negative offset": {Repository: repo, Window: port.Window{Offset: -1, Limit: 1}},
	} {
		if _, _, err := vs.Groups(ctx, q); !errors.Is(err, kernel.ErrInvalid) {
			t.Fatalf("Groups with %s: %v, want %v", what, err, kernel.ErrInvalid)
		}
	}
}
