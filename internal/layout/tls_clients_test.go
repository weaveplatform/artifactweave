package layout

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/platform/testkit/repopath"
)

const tlsClientRule = "pass the runtime's revocation set and cover the client in TestAccRevocationConfigured"

var tlsClientSites = map[string]string{
	"internal/access/adapters/crowd/client.go":            "Crowd REST calls",
	"internal/access/adapters/ldap/client.go":             "one verified TLS connection per directory session",
	"internal/access/adapters/oidcidp/client.go":          "OAuth sign-in token, userinfo, discovery and key transports",
	"internal/access/core/idtoken/idtoken.go":             "OIDC discovery and key transports",
	"internal/artifacts/adapters/upstream/client.go":      "clones the resolver's configuration",
	"internal/artifacts/adapters/upstream/credentials.go": "builds the resolver's base configuration",
	"internal/artifacts/adapters/upstream/security.go":    "per-authority and proxy handshakes",
	"internal/platform/mail/sender.go":                    "SMTP implicit TLS and STARTTLS",
	"internal/platform/outbound/client.go":                "the pooled peer, push and worker transport",
	"internal/platform/outbound/proxy.go":                 "the fixed-origin client's TLS proxy",
}

// tlsServerFixtures build a tls.Config only to serve TLS, for test
// fixtures that model a remote party. A server's configuration makes no
// outbound client, so the revocation rule does not apply to it; a client
// configuration or handshake in these files is still reported.
var tlsServerFixtures = map[string]string{
	"internal/access/accesstest/tls.go": "loopback TLS servers for the identity-provider fixtures",
}

var revocationOptions = map[string]string{
	modulePath + "/internal/platform/outbound":            "ClientOptions",
	modulePath + "/internal/access/adapters/ldap":         "Client",
	modulePath + "/internal/access/adapters/crowd":        "Client",
	modulePath + "/internal/platform/mail":                "Sender",
	modulePath + "/internal/access/core/idtoken":          "Options",
	modulePath + "/internal/access/adapters/oidcidp":      "Options",
	modulePath + "/internal/artifacts/adapters/upstream":  "ResolverOptions",
	modulePath + "/internal/federation/adapters/peer":     "ClientOptions",
	modulePath + "/internal/federation/adapters/pushhttp": "Options",
	modulePath + "/internal/federation":                   "PushOptions",
	modulePath + "/internal/workers/core/runctx":          "Deps",
}

func TestUnitOutboundTLSClients(t *testing.T) {
	dir := repopath.Root(t)
	for _, root := range []string{"cmd", "internal"} {
		err := fs.WalkDir(os.DirFS(dir), root, func(rel string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if rel == "internal/devtools" || rel == "internal/platform/gen" {
					return fs.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(rel, ".go") || strings.HasSuffix(rel, "_test.go") {
				return nil
			}
			data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel)))
			if err != nil {
				return err
			}
			for _, msg := range tlsViolations(rel, data) {
				t.Error(msg)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

func tlsViolations(rel string, source []byte) []string {
	fs := token.NewFileSet()
	f, err := parser.ParseFile(fs, rel, source, parser.SkipObjectResolution)
	if err != nil {
		return []string{err.Error()}
	}
	imports := importNames(f)
	var problems []string
	helper := strings.HasPrefix(rel, "internal/platform/revocation/")
	site := tlsClientSites[rel] != "" || helper
	server := tlsServerFixtures[rel] != ""
	support := strings.HasPrefix(rel, "internal/artifacts/adapters/upstream/upstreamtest/") || strings.HasPrefix(rel, "internal/artifacts/adapters/upstream/fakeupstream/")
	report := func(n ast.Node, what string) {
		problems = append(problems, fmt.Sprintf("%v: %s; %s", fs.Position(n.Pos()), what, tlsClientRule))
	}
	ast.Inspect(f, func(node ast.Node) bool {
		switch n := node.(type) {
		case *ast.CompositeLit:
			pkg, name := literalName(n.Type, imports, modulePath+"/"+path.Dir(rel))
			if !site && (pkg == "crypto/tls" && name == "Config" && !server || pkg == "net/http" && name == "Transport") {
				report(n, "new outbound TLS client site")
			}
			if required, ok := revocationOptions[pkg]; ok && required == name && !hasRevocation(n) {
				report(n, "missing Revocation on "+name)
			}
		case *ast.SelectorExpr:
			if !site && n.Sel.Name == "TLSClientConfig" {
				report(n, "outbound TLS configuration")
			}
		case *ast.KeyValueExpr:
			if id, ok := n.Key.(*ast.Ident); !site && ok && id.Name == "TLSClientConfig" {
				report(n, "outbound TLS configuration")
			}
		case *ast.CallExpr:
			pkg, name := calledFunc(n, imports)
			if !site && pkg == "crypto/tls" && name == "Client" {
				report(n, "new TLS handshake")
			}
			if !helper && !support && pkg == modulePath+"/internal/platform/revocation" && name == "Off" {
				report(n, "disabled revocation in product code")
			}
		}
		return true
	})
	return problems
}

func literalName(typ ast.Expr, imports map[string]string, local string) (string, string) {
	switch n := typ.(type) {
	case *ast.Ident:
		return local, n.Name
	case *ast.SelectorExpr:
		if id, ok := n.X.(*ast.Ident); ok {
			return imports[id.Name], n.Sel.Name
		}
	}
	return "", ""
}

func hasRevocation(n *ast.CompositeLit) bool {
	for _, el := range n.Elts {
		if kv, ok := el.(*ast.KeyValueExpr); ok {
			if id, ok := kv.Key.(*ast.Ident); ok && id.Name == "Revocation" {
				return true
			}
		}
	}
	return false
}

func TestUnitOutboundTLSClientRuleDetectsViolations(t *testing.T) {
	src := `package demo
 import (
  t "crypto/tls"
  m "github.com/weaveplatform/artifactweave/internal/platform/mail"
  r "github.com/weaveplatform/artifactweave/internal/platform/revocation"
 )
 var a=t.Config{}
 var b=m.Sender{}
 var c=r.Off()
 var d=m.Sender{Revocation:c}
 `
	p := tlsViolations("internal/demo/client.go", []byte(src))
	if len(p) != 3 || !strings.Contains(p[0], "new outbound TLS") || !strings.Contains(p[1], "missing Revocation") || !strings.Contains(p[2], "disabled revocation") {
		t.Fatal(p)
	}
	// A server fixture may build a tls.Config to serve, but not configure
	// a client or a handshake.
	fixture := `package demo
 import (
  t "crypto/tls"
  h "net/http"
 )
 var a=t.Config{}
 var b=h.Transport{TLSClientConfig: &a}
 var c=t.Client(nil, &a)
 `
	p = tlsViolations("internal/access/accesstest/tls.go", []byte(fixture))
	if len(p) != 3 || !strings.Contains(p[0], "new outbound TLS") || !strings.Contains(p[1], "outbound TLS configuration") || !strings.Contains(p[2], "new TLS handshake") {
		t.Fatal(p)
	}
}
