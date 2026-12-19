package specoracle

import "errors"

// Sources is the committed source catalogue, api/oracle-sources.json: every
// documentation family the oracle knows of, fetched or not, and every path
// prefix the fetched operations use.
type Sources struct {
	Sources []Source `json:"sources"`
	Roots   []Root   `json:"roots"`
}

// Source is one documentation family.
type Source struct {
	Slug      string   `json:"slug"`
	Index     string   `json:"index,omitempty"`
	Project   string   `json:"project"`
	Status    string   `json:"status"`
	CoveredBy string   `json:"covered_by,omitempty"`
	Reason    string   `json:"reason,omitempty"`
	Reference string   `json:"reference,omitempty"`
	Phases    []string `json:"phases,omitempty"`
	Checked   string   `json:"checked"`
}

// Root is one path prefix of the fetched operations, with the bundled spec
// that serves it or the phases that will.
type Root struct {
	Prefix  string   `json:"prefix"`
	Product string   `json:"product"`
	Spec    string   `json:"spec,omitempty"`
	Phases  []string `json:"phases,omitempty"`
}

var errSourcesUnwritten = errors.New("specoracle: ReadSources is not written yet")

// ReadSources reads and checks the catalogue at path.
func ReadSources(string) (Sources, error) {
	return Sources{}, errSourcesUnwritten
}

// Indexes returns the index URLs of the rows with the given status.
func (Sources) Indexes(string) []string { return nil }
