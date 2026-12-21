package capabilityinventory

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// The fixture's sources of the operations sync: four spec operations, one in
// each state the sync gives a default of its own, and a catalogue with one
// key a spec declares, one the baseline has findings for and one no spec
// declares.
const (
	routeImplemented = "GET /artifactory/api/repositories/{repoKey}"
	routeNative      = "GET /artifactory/api/docker/{repo-key}/v2/_catalog"
	routeLimited     = "POST /artifactory/api/search/artifact"
	routeStub        = "POST /artifactory/api/system/configuration"
	keyOracleOnly    = "GET /mc/api/v1/services/{}"
	keyNative        = "GET /artifactory/api/docker/{}/v2/_catalog"
	routeMount       = "GET /v2/*"
	stateMounted     = "partial: mounted handwritten dispatch; may refuse unsupported paths or modes"
)

func fixtureLedger() []ledgerRow {
	return []ledgerRow{
		{Route: routeImplemented, Spec: "artifactory.openapi.yaml", OperationID: "getRepository", State: LedgerImplemented},
		{Route: routeNative, Spec: "artifactory.openapi.yaml", OperationID: "listDockerRepositories", State: LedgerNative},
		{Route: routeLimited, Spec: "artifactory.openapi.yaml", OperationID: "searchArtifact", State: LedgerLimited},
		{Route: routeStub, Spec: "artifactory.openapi.yaml", OperationID: "saveConfiguration", State: LedgerStub},
		// A hand-written-only binding: no spec, and a row of its own.
		{Route: routeMount, State: stateMounted, Handler: "internal/app/router.go: docker.serveRoot-fm"},
	}
}

// writeOperationSources writes the ledger, the catalogue and the baseline
// the operations sync reads.
func writeOperationSources(t *testing.T, root string, ledger []ledgerRow) {
	t.Helper()
	writeFile(t, root, LedgerPath, encode(t, ledger))
	writeFile(t, root, CataloguePath, encode(t, map[string]any{"operations": []map[string]string{
		{"key": "GET /artifactory/api/repositories/{}", "family": "artifactory"},
		{"key": keyNative, "family": "artifactory"},
		{"key": keyOracleOnly, "family": "mission-control"},
		// A key two families list is one row.
		{"key": keyOracleOnly, "family": "platform"},
	}}))
	writeFile(t, root, BaselinePath, encode(t, map[string]any{
		"missing":   []string{keyOracleOnly},
		"divergent": map[string][]string{keyNative: {"missing response 400 property errors[].status"}},
	}))
}

func TestUnitSyncOperations(t *testing.T) {
	f := validFixture()
	f.ops.Rows = nil
	root, dir := f.write(t)
	writeOperationSources(t, root, fixtureLedger())
	if err := Sync(dir, root, SyncOperations); err != nil {
		t.Fatalf("Sync: %v", err)
	}
	inv, found := Load(dir)
	if len(found) != 0 {
		t.Fatalf("Load after Sync: %v", found)
	}
	spec := func(id, state, key string) map[string]string {
		attrs := map[string]string{"spec": "artifactory.openapi.yaml", "operation_id": id, "ledger_state": state}
		if key != "" {
			attrs["oracle_key"] = key
		}
		return attrs
	}
	want := []Row{
		{
			Subject: routeNative, Schema: SchemaDivergent, Runtime: RuntimePartial,
			Attrs: spec("listDockerRepositories", LedgerNative, keyNative),
		},
		{
			Subject: routeImplemented, Schema: SchemaPresent, Runtime: RuntimeDelivered,
			Evidence: []Evidence{{Path: LedgerPath, Anchor: routeImplemented}},
			Attrs:    spec("getRepository", LedgerImplemented, "GET /artifactory/api/repositories/{}"),
		},
		{Subject: keyOracleOnly, Schema: SchemaAbsent, Runtime: RuntimeAbsent, Attrs: map[string]string{"origin": OriginOracle}},
		{Subject: routeLimited, Schema: SchemaPresent, Runtime: RuntimePartial, Attrs: spec("searchArtifact", LedgerLimited, "")},
		{Subject: routeStub, Schema: SchemaPresent, Runtime: RuntimeStub, Attrs: spec("saveConfiguration", LedgerStub, "")},
	}
	// The mount sorts before the other rows: "GET /v" follows "GET /m".
	want = slices.Insert(want, 3, Row{
		Subject: routeMount, Schema: SchemaNotApplicable, Runtime: RuntimePartial,
		Attrs: map[string]string{"ledger_state": stateMounted, "handler": "internal/app/router.go: docker.serveRoot-fm"},
	})
	got := inv.Files[operationKind].Rows
	if len(got) != len(want) {
		t.Fatalf("Sync wrote %d rows, want %d: %+v", len(got), len(want), got)
	}
	for i := range want {
		g, w := got[i], want[i]
		if g.Subject != w.Subject || g.Schema != w.Schema || g.Runtime != w.Runtime || g.Gap != "" ||
			!slices.Equal(g.Evidence, w.Evidence) || !equalAttrs(g.Attrs, w.Attrs) {
			t.Errorf("row %d: %+v, want %+v", i, g, w)
		}
	}

	before := readInventory(t, dir)
	if err := Sync(dir, root, SyncOperations); err != nil {
		t.Fatalf("second Sync: %v", err)
	}
	if after := readInventory(t, dir); !equalFiles(before, after) {
		t.Error("a second sync changed a file")
	}
}

func TestUnitSyncOperationsKeepsDecisions(t *testing.T) {
	f := validFixture()
	f.ops.Rows = []Row{
		// A reviewer's decision on the limited operation, an attribute that
		// no longer applies, and a row whose operation has gone.
		{
			Subject: routeLimited, Schema: SchemaAbsent, Runtime: RuntimePartial, Gap: gapOpen, Note: "Reviewed by hand.",
			Attrs: map[string]string{"spec": "old.yaml", "oracle_key": "POST /artifactory/api/search/artifact"},
		},
		{Subject: opStub, Schema: SchemaPresent, Runtime: RuntimeStub},
	}
	root, dir := f.write(t)
	ledger := fixtureLedger()
	// The limited operation's ledger state changes under the decision.
	ledger[2].State = LedgerImplemented
	writeOperationSources(t, root, ledger)
	if err := Sync(dir, root, SyncOperations); err != nil {
		t.Fatalf("Sync: %v", err)
	}
	inv, found := Load(dir)
	if len(found) != 0 {
		t.Fatalf("Load after Sync: %v", found)
	}
	r, _ := inv.Row(operationKind, routeLimited)
	if r.Runtime != RuntimePartial || r.Gap != gapOpen || r.Note != "Reviewed by hand." || len(r.Evidence) != 0 {
		t.Errorf("the decision changed: %+v", r)
	}
	if r.Schema != SchemaPresent || r.Attrs["ledger_state"] != LedgerImplemented || r.Attrs["spec"] != "artifactory.openapi.yaml" {
		t.Errorf("the machine fields were not refreshed: %+v", r)
	}
	if _, has := r.Attrs["oracle_key"]; has {
		t.Errorf("an attribute that no longer applies was kept: %v", r.Attrs)
	}
	if _, kept := inv.Row(operationKind, opStub); !kept {
		t.Error("the sync deleted a row")
	}
}

func TestUnitSyncOperationsSources(t *testing.T) {
	root, dir := validFixture().write(t)
	if err := Sync(dir, root, SyncOperations); !errors.Is(err, errSyncSources) || !strings.Contains(err.Error(), LedgerPath) {
		t.Errorf("Sync without the ledger: %v", err)
	}
	writeOperationSources(t, root, nil)
	if err := Sync(dir, root, SyncOperations); !errors.Is(err, errEmptySource) {
		t.Errorf("Sync with an empty ledger: %v", err)
	}
	for _, tc := range []struct{ path, body, want string }{
		{BaselinePath, "[", BaselinePath + " does not decode"},
		{CataloguePath, "{}", CataloguePath + ": holds no operation"},
		{CataloguePath, "[", CataloguePath + " does not decode"},
	} {
		writeOperationSources(t, root, fixtureLedger())
		writeFile(t, root, tc.path, tc.body)
		if err := Sync(dir, root, SyncOperations); !errors.Is(err, errSyncSources) || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("Sync with %s = %q: %v", tc.path, tc.body, err)
		}
	}
}

func TestUnitLedgerEvidence(t *testing.T) {
	for _, tc := range []struct{ name, anchor, want string }{
		{"an implemented route resolves", routeImplemented, ""},
		{"a stub is not evidence", routeStub, `is in ledger state "stub: 501", which is not evidence of delivery`},
		{"a native dispatcher is not evidence", routeNative, "which is not evidence of delivery"},
		{"an unknown route", "GET /artifactory/api/none", `no ledger route "GET /artifactory/api/none"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := validFixture()
			// Two rows name the ledger, so the second reads the decoded copy.
			for _, subject := range []string{opDelivered, opBinding} {
				r := f.row(&f.ops, subject)
				*r = Row{
					Subject: subject, Schema: SchemaPresent, Runtime: RuntimeDelivered,
					Evidence: []Evidence{{Path: LedgerPath, Anchor: tc.anchor}},
				}
			}
			root, dir := f.write(t)
			writeOperationSources(t, root, fixtureLedger())
			got := problems(t, dir, root, listedStub)
			if tc.want == "" {
				if len(got) != 0 {
					t.Fatalf("problems: %q", got)
				}
				return
			}
			if len(got) != 2 || !strings.Contains(got[0], tc.want) || !strings.Contains(got[1], tc.want) {
				t.Fatalf("problems %q, want two containing %q", got, tc.want)
			}
		})
	}

	// A ledger that does not decode proves nothing, and a file that merely
	// ends like the ledger's path is not the ledger.
	f := validFixture()
	f.row(&f.ops, opDelivered).Evidence = []Evidence{
		{Path: LedgerPath, Anchor: routeImplemented},
		{Path: "copy/" + LedgerPath, Anchor: routeImplemented},
	}
	root, dir := f.write(t)
	writeFile(t, root, LedgerPath, "{")
	got := problems(t, dir, root, listedStub)
	for _, want := range []string{"does not decode as the API ledger", `path "copy/` + LedgerPath + `" has no evidence form`} {
		if !containing(got, want) {
			t.Errorf("no problem contains %q; got %q", want, got)
		}
	}
}

func TestUnitSyncHandwrittenOperations(t *testing.T) {
	const (
		aliasOfStub   = "GET /artifactory/api/download/{repoKey}/*"
		specOfAlias   = "GET /artifactory/api/download/{repoKey}/{filePath}"
		refused       = "POST /xray/*"
		absent        = "GET /mc/*"
		stubAlone     = "GET /artifactory/api/other/*"
		stubHandler   = "internal/app/router.go: handwrittenStub"
		mountHandler  = "internal/app/router.go: docker.serveRoot-fm"
		movedHandler  = "internal/app/router.go: docker.serve-fm"
		formatBinding = "format-class npm/*"
	)
	ledger := []ledgerRow{
		{Route: specOfAlias, Spec: "artifactory.openapi.yaml", OperationID: "artifactSyncDownload", State: LedgerStub, Handler: stubHandler},
		{Route: aliasOfStub, State: LedgerStub, Handler: stubHandler},
		{Route: refused, State: stateMounted, Handler: "internal/app/router.go: internal/app.notSupported.func1"},
		{Route: absent, State: stateMounted, Handler: "internal/app/router.go: internal/app.notFound"},
		{Route: stubAlone, State: LedgerStub, Handler: stubHandler},
		{Route: routeMount, State: stateMounted, Handler: mountHandler},
	}
	f := validFixture()
	f.ops.Rows = nil
	root, dir := f.write(t)
	writeOperationSources(t, root, ledger)
	if err := Sync(dir, root, SyncOperations); err != nil {
		t.Fatalf("Sync: %v", err)
	}
	inv, found := Load(dir)
	if len(found) != 0 {
		t.Fatalf("Load after Sync: %v", found)
	}
	// One case for each default, tried in the order the sync tries them.
	for subject, want := range map[string]Row{
		aliasOfStub: {Runtime: RuntimeBinding, CoveredBy: []string{"operation " + specOfAlias}},
		refused:     {Runtime: RuntimeRefused},
		absent:      {Runtime: RuntimeAbsent},
		stubAlone:   {Runtime: RuntimeStub},
		routeMount:  {Runtime: RuntimePartial},
	} {
		got, ok := inv.Row(operationKind, subject)
		if !ok || got.Schema != SchemaNotApplicable || got.Runtime != want.Runtime || !slices.Equal(got.CoveredBy, want.CoveredBy) ||
			got.Gap != "" || len(got.Evidence) != 0 || len(got.Attrs) != 2 || got.Attrs["handler"] == "" || got.Attrs["ledger_state"] == "" {
			t.Errorf("%s: %+v, want runtime %s covered by %v", subject, got, want.Runtime, want.CoveredBy)
		}
	}

	// A reviewer decides the mount: JFrog documents it, and a format owns
	// it, and a decision's hand-off is answered on it. All three survive a
	// sync in which the handler's symbol has moved.
	file := inv.Files[operationKind]
	for i := range file.Rows {
		if file.Rows[i].Subject == routeMount {
			file.Rows[i].Schema, file.Rows[i].Runtime = SchemaAbsent, RuntimeBinding
			file.Rows[i].CoveredBy = []string{formatBinding}
			file.Rows[i].Attrs[attrHandoff] = "0038"
			file.Rows[i].Attrs[attrApplicability] = ApplicabilityServed
			file.Rows[i].Attrs[attrApplicabilityEvidence] = "S"
		}
	}
	inv.Files[operationKind] = file
	if err := Write(dir, inv); err != nil {
		t.Fatal(err)
	}
	ledger[5].Handler = movedHandler
	writeOperationSources(t, root, ledger)
	if err := Sync(dir, root, SyncOperations); err != nil {
		t.Fatalf("second Sync: %v", err)
	}
	inv, _ = Load(dir)
	got, _ := inv.Row(operationKind, routeMount)
	if got.Schema != SchemaAbsent || got.Runtime != RuntimeBinding || !slices.Equal(got.CoveredBy, []string{formatBinding}) ||
		got.Attrs["handler"] != movedHandler || got.Attrs[attrHandoff] != "0038" ||
		got.Attrs[attrApplicability] != ApplicabilityServed || got.Attrs[attrApplicabilityEvidence] != "S" {
		t.Errorf("the mount after a sync that moved its handler: %+v", got)
	}
}

func TestUnitSyncParity(t *testing.T) {
	const (
		first  = keyNative + " :: missing response 400 property errors[].status"
		second = keyNative + " :: missing response 404"
		gone   = keyNative + " :: missing response 500"
	)
	f := validFixture()
	f.ops.Rows = nil
	// A row a person decided, and one whose finding is no longer in the
	// baseline.
	f.addRow(parityKind, Row{Subject: first, Schema: SchemaDivergent, Runtime: RuntimePartial, Gap: gapOpen, Note: "decided"})
	f.addRow(parityKind, Row{Subject: gone, Schema: SchemaDivergent, Runtime: RuntimePartial, Gap: gapOpen})
	root, dir := f.write(t)
	writeOperationSources(t, root, fixtureLedger())
	baseline := func(divergent map[string][]string) {
		writeFile(t, root, BaselinePath, encode(t, map[string]any{"missing": []string{keyOracleOnly}, "divergent": divergent}))
	}
	baseline(map[string][]string{keyNative: {"missing response 400 property errors[].status", "missing response 404"}})
	for _, kind := range []string{SyncOperations, SyncParity, SyncParity} {
		if err := Sync(dir, root, kind); err != nil {
			t.Fatalf("Sync %s: %v", kind, err)
		}
	}
	inv, _ := Load(dir)
	rows := inv.Files[parityKind].Rows
	operation := map[string]string{"operation": routeNative}
	want := []Row{
		{Subject: first, Schema: SchemaDivergent, Runtime: RuntimePartial, Gap: gapOpen, Note: "decided", Attrs: operation},
		{Subject: second, Schema: SchemaDivergent, Runtime: RuntimePartial, Attrs: operation},
	}
	if !reflect.DeepEqual(rows, want) {
		t.Fatalf("parity rows after the sync:\n%+v\nwant:\n%+v", rows, want)
	}

	// A baseline key that is the oracle key of no spec operation, as after
	// a path is renamed in a spec and not in the baseline, is named.
	baseline(map[string][]string{"GET /artifactory/api/renamed/{}": {"missing response 404"}})
	err := Sync(dir, root, SyncParity)
	if !errors.Is(err, errParityOperation) || !strings.Contains(err.Error(), "GET /artifactory/api/renamed/{}") {
		t.Fatalf("Sync with a key no operation has: %v", err)
	}
	writeFile(t, root, BaselinePath, "{")
	if err := Sync(dir, root, SyncParity); !errors.Is(err, errSyncSources) {
		t.Fatalf("Sync with a baseline that does not decode: %v", err)
	}
}
