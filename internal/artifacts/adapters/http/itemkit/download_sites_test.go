package itemkit_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/platform/testkit/repopath"
)

// siteKind is how a handler that writes content to a client stands with
// the download gates (HOOK-01).
type siteKind int

const (
	// gated: the content is an item's, and the site reaches
	// beforeDownload (GateDownload) before it opens, redirects or counts it.
	gated siteKind = iota + 1
	// generated: indexes, metadata, packuments, repodata, checksums and
	// other documents artifactweave computes rather than stores. They are
	// not artifact downloads, and no gate runs for them [I].
	generated
)

type site struct {
	kind siteKind
	why  string
}

// downloadSites classifies every handler function, by file and function,
// that calls http.ServeContent, io.Copy into its response writer, or a
// blob store's Open. A new one fails TestUnitDownloadSitesAreGated until it
// is listed here.
var downloadSites = map[string]site{
	// The item kit.
	"adapters/http/itemkit/items.go:Kit.serveFile": {
		gated,
		"every item download: beforeDownload runs first, before the 304, the redirect and Blobs.Open",
	},
	"adapters/http/itemkit/archive_entry.go:Kit.getArchiveEntry": {
		gated,
		"an archive entry: beforeDownload runs before the archive is read for the entry",
	},
	"adapters/http/itemkit/public_key.go:Kit.publicKeyContent": {
		gated,
		"the RPM public key file, read inside serveFile after its gate",
	},
	"adapters/http/itemkit/pom_cleanup.go:Kit.pomBytes": {
		generated,
		"reads a stored POM to rewrite it for a deploy; nothing is served",
	},
	"adapters/http/itemkit/preconditions.go:ServeContent": {
		generated,
		"the helper the protocols serve the indexes and metadata they compute with; " +
			"P2's archive entry, a file, calls it after GateDownload",
	},
	"adapters/http/itemkit/preconditions.go:serveChecksum": {
		generated,
		"a checksum sidecar computed from the item's recorded checksums",
	},
	"adapters/http/itemkit/redirect.go:answerPreconditions": {
		generated,
		"answers a conditional request from validators with an empty body; no content",
	},
	"adapters/http/itemkit/download_outcome.go:downloadWriter.ReadFrom": {
		generated,
		"the after-download seam's pass-through writer (HOOK-09), under a response already decided",
	},
	// The router kit's shared stream server and writers.
	"adapters/http/pkgroute/source.go:ServeNamedStream": {
		gated,
		"reached after the gate: serveRemoteStream and ServeResult gate a remote file's stream, " +
			"and the registry's remote pull gates before ServeStream; a stream without a path is a document the protocol built",
	},
	"adapters/http/pkgroute/conditional.go:RangeRefusalWriter.ReadFrom": {
		generated,
		"a pass-through writer under a response already decided; no content of its own",
	},
	// The Docker registry.
	"ecosystem/docker/http/manifests.go:Registry.serveManifest": {
		gated,
		"gateDownload runs first, before the manifest is opened, decided as unchanged or redirected",
	},
	"ecosystem/docker/http/blobs.go:Registry.streamBlob": {
		gated,
		"serveBlob's default; getBlob and the virtual pull gate before calling it",
	},
	"ecosystem/docker/http/remote.go:Registry.remoteStream": {
		gated,
		"opens the cached copy for serveRemoteResult, which gates before it sends any of it",
	},
	"ecosystem/docker/http/virtual_foreign.go:Registry.virtualForeignDescriptor": {
		generated,
		"reads a member's manifest to find a foreign layer's descriptor; nothing is served",
	},
	"ecosystem/docker/http/virtual_write.go:Registry.importManifest": {
		generated,
		"copies a manifest into a virtual's deployment repository on a push; nothing is served",
	},
	// Indexes and metadata the protocols read to compute their documents.
	"ecosystem/alpine/http/alpine.go:alpineItems.readAlpineBlob": {
		generated,
		"reads APKINDEX archives to merge a virtual repository's index",
	},
	"ecosystem/cran/http/cran.go:CranAPI.readCranBlob": {
		generated,
		"reads PACKAGES indexes to merge a virtual repository's index",
	},
	"ecosystem/debian/http/debian.go:DebianAPI.readDebianBlob": {
		generated,
		"reads Release and Packages indexes to merge and sign a virtual or snapshot index",
	},
	"ecosystem/opkg/http/opkg.go:opkgItems.readOpkgBlob": {
		generated,
		"reads Packages indexes to merge a virtual repository's index",
	},
	"ecosystem/rpm/http/rpm.go:RPMAPI.rpmBlob": {
		generated,
		"reads repodata documents to merge a virtual repository's repodata",
	},
	"ecosystem/composer/http/composer.go:handler.hosted": {
		generated,
		"reads stored composer.json documents to build the packages metadata",
	},
	"ecosystem/helm/http/helm.go:handler.read": {
		generated,
		"serves index.yaml, the chart index, rewritten per request",
	},
	"ecosystem/maven/http/metadata_item.go:readMetadataMember": {
		generated,
		"reads members' maven-metadata.xml to merge a virtual repository's",
	},
	"ecosystem/pub/http/remote.go:handler.metadataBytes": {
		generated,
		"reads a remote's package metadata to rewrite its archive URLs",
	},
	"ecosystem/puppet/http/remote.go:handler.metadataBytes": {
		generated,
		"reads a remote's module metadata to rewrite its file URLs",
	},
	"ecosystem/huggingface/http/resolve_headers.go:resolveWriter.ReadFrom": {
		generated,
		"a pass-through writer under a response already decided; no content of its own",
	},
	"ecosystem/p2/http/p2_external.go:p2Items.p2ReadUpstream": {
		generated,
		"reads P2 composite and artifacts metadata to resolve a child repository",
	},
	// Files the protocols serve themselves.
	"ecosystem/p2/http/p2.go:p2Items.serveP2Archive": {
		gated,
		"a file of a remote P2 site archive: GateDownload runs before the archive is read",
	},
	"ecosystem/vcs/http/vcs_download.go:VCSAPI.vcsOpenResult": {
		gated,
		"opens a VCS archive that vcsResponse and the nested routes gate (VCSAPI.gate) before sending",
	},
	"ecosystem/vcs/http/vcs_routes.go:VCSAPI.vcsResultBytes": {
		gated,
		"reads a peer's refs or a file that the routes gate (VCSAPI.gate) before sending; refs are a listing",
	},
}

// handlerDirs are the trees whose packages hold handlers: the artifacts
// HTTP adapters and every ecosystem's http package.
func handlerDir(rel string) bool {
	return strings.HasPrefix(rel, "adapters/http/") ||
		strings.HasPrefix(rel, "ecosystem/") && strings.Contains(rel, "/http/")
}

// TestUnitDownloadSitesAreGated: every handler site that serves content is
// classified as gated or generated, and every classified site still exists.
func TestUnitDownloadSitesAreGated(t *testing.T) {
	root := filepath.Join(repopath.Root(t), "internal", "artifacts")
	found := map[string]bool{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return err
		}
		rel := filepath.ToSlash(strings.TrimPrefix(p, root+string(filepath.Separator)))
		if !handlerDir(rel) {
			return nil
		}
		src, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		for _, fn := range contentSites(t, rel, src) {
			found[rel+":"+fn] = true
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var missing, stale []string
	for k := range found {
		if _, ok := downloadSites[k]; !ok {
			missing = append(missing, k)
		}
	}
	for k := range downloadSites {
		if !found[k] {
			stale = append(stale, k)
		}
	}
	slices.Sort(missing)
	slices.Sort(stale)
	for _, k := range missing {
		t.Errorf("%s serves content to a client and is not classified: gate it (beforeDownload, GateDownload) "+
			"and list it as gated, or list it as generated with the reason", k)
	}
	for _, k := range stale {
		t.Errorf("%s is classified but no longer serves content: remove it from downloadSites", k)
	}
}

// TestUnitDownloadSiteScanFindsANewSite: the scan finds each kind of call,
// so a new ServeContent site fails the inventory.
func TestUnitDownloadSiteScanFindsANewSite(t *testing.T) {
	src := `package x
func (h *H) serve(w http.ResponseWriter, r *http.Request) { http.ServeContent(w, r, "", t, c) }
func copyIt(w http.ResponseWriter) { io.Copy(w, body) }
func (h H) open() { h.blobs.Open(ctx, sum) }
func (h H) other() { h.files.Open("x"); io.Copy(buf, body) }
`
	got := contentSites(t, "x.go", []byte(src))
	if !slices.Equal(got, []string{"H.serve", "copyIt", "H.open"}) {
		t.Fatalf("found %v", got)
	}
}

// contentSites returns the functions of the Go file src that call
// http.ServeContent, io.Copy into w (the handler's writer), or Open on a
// blob store (a receiver or variable named blobs or Blobs).
func contentSites(t *testing.T, name string, src []byte) []string {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), name, src, 0)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, decl := range f.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		hit := false
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || hit {
				return !hit
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			switch {
			case isIdent(sel.X, "http") && sel.Sel.Name == "ServeContent":
				hit = true
			case isIdent(sel.X, "io") && sel.Sel.Name == "Copy" && len(call.Args) > 0 && writesResponse(call.Args[0]):
				hit = true
			case sel.Sel.Name == "Open" && blobStore(sel.X):
				hit = true
			}
			return !hit
		})
		if hit {
			out = append(out, funcName(fn))
		}
	}
	return out
}

func isIdent(e ast.Expr, name string) bool {
	id, ok := e.(*ast.Ident)
	return ok && id.Name == name
}

// writesResponse reports whether e is the handler's writer: w, or a field
// of it such as w.ResponseWriter.
func writesResponse(e ast.Expr) bool {
	switch x := e.(type) {
	case *ast.Ident:
		return x.Name == "w"
	case *ast.SelectorExpr:
		return writesResponse(x.X)
	}
	return false
}

// blobStore reports whether e names a blob store: blobs, Blobs, or a field
// so named.
func blobStore(e ast.Expr) bool {
	var name string
	switch x := e.(type) {
	case *ast.Ident:
		name = x.Name
	case *ast.SelectorExpr:
		name = x.Sel.Name
	}
	return strings.EqualFold(name, "blobs")
}

func funcName(fn *ast.FuncDecl) string {
	if fn.Recv == nil || len(fn.Recv.List) == 0 {
		return fn.Name.Name
	}
	t := fn.Recv.List[0].Type
	if s, ok := t.(*ast.StarExpr); ok {
		t = s.X
	}
	if id, ok := t.(*ast.Ident); ok {
		return id.Name + "." + fn.Name.Name
	}
	return fn.Name.Name
}

// TestUnitAfterDownloadSeamIsTheGate: the after-download actions (HOOK-09)
// cover exactly the sites BEFORE_DOWNLOAD does because the seam is the
// gate's entry. GateDownload records the file before it asks the gate,
// and BEFORE_DOWNLOAD is asked nowhere but behind it, so a new download
// site cannot run the before-action without the after-actions.
func TestUnitAfterDownloadSeamIsTheGate(t *testing.T) {
	root := filepath.Join(repopath.Root(t), "internal", "artifacts")
	gateFile := filepath.Join(root, "adapters", "http", "itemkit", "download_gate.go")
	src, err := os.ReadFile(gateFile)
	if err != nil {
		t.Fatal(err)
	}
	f, err := parser.ParseFile(token.NewFileSet(), gateFile, src, 0)
	if err != nil {
		t.Fatal(err)
	}
	var first ast.Stmt
	for _, decl := range f.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && funcName(fn) == "Kit.GateDownload" && len(fn.Body.List) > 0 {
			first = fn.Body.List[0]
		}
	}
	call, ok := first.(*ast.ExprStmt)
	if !ok || !callsMethod(call.X, "noteDownload") {
		t.Fatal("Kit.GateDownload must record the download (noteDownload) before anything else")
	}
	// BEFORE_DOWNLOAD's name appears in the gate's own function alone.
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") ||
			strings.HasSuffix(p, filepath.Join("api", "hooks.go")) {
			return err
		}
		src, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		file, err := parser.ParseFile(token.NewFileSet(), p, src, 0)
		if err != nil {
			return err
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil || p == gateFile && funcName(fn) == "Kit.gateDownload" {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				if sel, ok := n.(*ast.SelectorExpr); ok && sel.Sel.Name == "ActionBeforeDownload" {
					t.Errorf("%s:%s asks BEFORE_DOWNLOAD outside GateDownload, bypassing the after-download seam",
						p, funcName(fn))
				}
				return true
			})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// callsMethod reports whether e calls a method or function named name.
func callsMethod(e ast.Expr, name string) bool {
	call, ok := e.(*ast.CallExpr)
	if !ok {
		return false
	}
	switch fn := call.Fun.(type) {
	case *ast.SelectorExpr:
		return fn.Sel.Name == name
	case *ast.Ident:
		return fn.Name == name
	}
	return false
}
