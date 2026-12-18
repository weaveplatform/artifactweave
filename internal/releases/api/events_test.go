package api_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/weaveplatform/artifactweave/internal/releases/api"
)

// TestUnitEventPayloadsHoldNoSecretField scans every event payload type,
// field by field and through nested structs and slices, for a field that
// could carry secret material: a signature, a key, a passphrase, a token,
// a password or the manifest. Payloads describe transitions only.
func TestUnitEventPayloadsHoldNoSecretField(t *testing.T) {
	forbidden := []string{"signature", "key", "passphrase", "token", "password", "secret", "manifest", "jws"}
	// project_key names a project, not a cryptographic key; via_token only
	// says whether the actor signed in with a token (outbox.Actor).
	allowed := map[string]bool{"project_key": true, "via_token": true}
	var scan func(path string, typ reflect.Type)
	scan = func(path string, typ reflect.Type) {
		switch typ.Kind() {
		case reflect.Pointer, reflect.Slice:
			scan(path, typ.Elem())
			return
		case reflect.Struct:
		default:
			return
		}
		for i := range typ.NumField() {
			f := typ.Field(i)
			name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
			if name == "" {
				name = f.Name
			}
			lower := strings.ToLower(name)
			for _, word := range forbidden {
				if strings.Contains(lower, word) && !allowed[lower] {
					t.Errorf("%s.%s may carry secret material", path, name)
				}
			}
			scan(path+"."+name, f.Type)
		}
	}
	for _, p := range []any{api.BundleEvent{}, api.DistributionEvent{}, api.DestinationEvent{}, api.ArtifactoryBundleEvent{}} {
		typ := reflect.TypeOf(p)
		scan(typ.Name(), typ)
	}
}
