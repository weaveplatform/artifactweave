package signing

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"

	"github.com/weaveplatform/artifactweave/internal/releases/core/model"
)

// Manifest is what a release bundle version's signature covers: its name,
// version and frozen artifacts. The byte form Canonical writes is
// artifactweave's own [I]: JFrog's internal manifest is not visible, and P37
// owns interoperability with it.
//
// The fields are declared in key order, so encoding/json writes the object
// keys sorted without a map.
type Manifest struct {
	Artifacts []ManifestArtifact `json:"artifacts"`
	Name      string             `json:"name"`
	Version   string             `json:"version"`
}

// ManifestArtifact is one artifact of a Manifest; Checksum is its SHA-256.
type ManifestArtifact struct {
	Checksum       string                 `json:"checksum"`
	Props          []model.PropertyValues `json:"props"`
	SourceRepoPath string                 `json:"source_repo_path"`
	TargetRepoPath string                 `json:"target_repo_path"`
}

// Canonical writes b's manifest over arts as compact UTF-8 JSON: object keys
// sorted, artifacts sorted by target path (then source path), properties by
// key and each property's values sorted. The same bundle in any input order
// gives the same bytes, which is what makes a signature over them
// reproducible. arts is not modified.
func Canonical(b model.ReleaseBundle, arts []model.BundleArtifact) []byte {
	m := Manifest{Name: b.Name, Version: b.Version, Artifacts: make([]ManifestArtifact, 0, len(arts))}
	for _, a := range arts {
		props := make([]model.PropertyValues, 0, len(a.Props))
		for _, p := range a.Props {
			values := append([]string{}, p.Values...)
			slices.Sort(values)
			props = append(props, model.PropertyValues{Key: p.Key, Values: values})
		}
		slices.SortStableFunc(props, func(x, y model.PropertyValues) int { return cmp.Compare(x.Key, y.Key) })
		m.Artifacts = append(m.Artifacts, ManifestArtifact{
			Checksum: a.Checksums.SHA256, Props: props, SourceRepoPath: a.SourcePath, TargetRepoPath: a.TargetPath,
		})
	}
	slices.SortStableFunc(m.Artifacts, func(x, y ManifestArtifact) int {
		return cmp.Or(cmp.Compare(x.TargetRepoPath, y.TargetRepoPath), cmp.Compare(x.SourceRepoPath, y.SourceRepoPath))
	})
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	// json.Marshal would write <, > and & as \u escapes; the manifest keeps
	// them as the UTF-8 they are, so another implementation that writes
	// plain JSON produces the same bytes.
	enc.SetEscapeHTML(false)
	// Encoding strings, slices and plain structs cannot fail.
	_ = enc.Encode(m)
	return bytes.TrimSuffix(out.Bytes(), []byte("\n"))
}

// Digest is canonical's lower-case hex SHA-256, the value a sign answers in
// X-Checksum-Sha256.
func Digest(canonical []byte) string {
	sum := sha256.Sum256(canonical)
	return hex.EncodeToString(sum[:])
}
