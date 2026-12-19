package specoracle

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"
)

// The statuses of a catalogue row.
const (
	// SourceFetched: the family is in the command's index list and the
	// inventory holds its operations.
	SourceFetched = "fetched"
	// SourceProseOnly: the site lists the family and no page of it has a
	// definition. CheckFamilies would fail on it, so it is never fetched.
	SourceProseOnly = "prose-only"
	// SourceDuplicate: the site lists the family and every operation of it
	// is another family's.
	SourceDuplicate = "duplicate"
	// SourceUnpublished: the product has no reference family at all.
	SourceUnpublished = "unpublished"
)

// Sources is the committed source catalogue, api/oracle-sources.json: every
// documentation family the oracle knows of, fetched or not, and every path
// prefix the fetched operations use. It holds slugs, URLs, prefixes and the
// project's own words, never JFrog's prose (decision 0001).
type Sources struct {
	Sources []Source `json:"sources"`
	Roots   []Root   `json:"roots"`
}

// Source is one documentation family.
type Source struct {
	// Slug is FamilySlug(Index) for a row with an index, so it is the
	// family name the inventory and the cache use.
	Slug string `json:"slug"`
	// Index is the family's llms.txt; an unpublished row has none.
	Index string `json:"index,omitempty"`
	// Project is the documentation project: the first path segment of Index.
	Project string `json:"project"`
	Status  string `json:"status"`
	// CoveredBy is the fetched slug that holds a duplicate row's operations.
	CoveredBy string `json:"covered_by,omitempty"`
	Reason    string `json:"reason,omitempty"`
	// Reference is the page that shows an unpublished row has no family.
	Reference string `json:"reference,omitempty"`
	// Phases are the plan phases that own the family's operations.
	Phases []string `json:"phases,omitempty"`
	// Checked is the date of the fetch or page read the row's facts come from.
	Checked string `json:"checked"`
}

// Root is one path prefix of the fetched operations, with the service
// directory under api/src that serves it or the phases that will.
type Root struct {
	Prefix  string   `json:"prefix"`
	Product string   `json:"product"`
	Spec    string   `json:"spec,omitempty"`
	Phases  []string `json:"phases,omitempty"`
}

// ErrSources is wrapped by every refusal of a catalogue file.
var ErrSources = errors.New("specoracle: invalid source catalogue")

var (
	sourcePhase   = regexp.MustCompile(`^P[0-9]+[a-z]?$`)
	sourceProject = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)
)

// ReadSources reads the catalogue at path and applies the rules that need
// nothing but the file: no unknown field, both lists in ascending byte order
// without a repeat, and each row's status, date, phases, slug and project
// well formed. Every refusal names the row. The rules that need the
// command's index list, the inventory or api/src are TestUnitSourceCatalogue
// in tools/specoracle, because this library must not import the command.
func ReadSources(path string) (Sources, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Sources{}, fmt.Errorf("specoracle: read source catalogue: %w", err)
	}
	var s Sources
	dec := json.NewDecoder(bytes.NewReader(raw))
	// The file is edited by hand: a misspelt field would otherwise read as
	// an absent one and pass the rules below.
	dec.DisallowUnknownFields()
	if err := dec.Decode(&s); err != nil {
		return Sources{}, fmt.Errorf("%w: %s: %w", ErrSources, path, err)
	}
	if err := s.check(); err != nil {
		return Sources{}, fmt.Errorf("%w: %s: %w", ErrSources, path, err)
	}
	return s, nil
}

// Indexes returns the index URLs of the rows with the given status, in file
// order.
func (s Sources) Indexes(status string) []string {
	var out []string
	for _, row := range s.Sources {
		if row.Status == status && row.Index != "" {
			out = append(out, row.Index)
		}
	}
	return out
}

// Catalogued returns the index URL of every row that has one, whatever its
// status: what CheckListed compares the docs site's list with.
func (s Sources) Catalogued() []string {
	var out []string
	for _, row := range s.Sources {
		if row.Index != "" {
			out = append(out, row.Index)
		}
	}
	return out
}

var (
	errSourceOrder    = errors.New("is not after the row before it; rows are in ascending byte order")
	errSourceRepeated = errors.New("is repeated")
	errSourceValue    = errors.New("is not allowed")
)

func (s Sources) check() error {
	slugs, indexes := map[string]bool{}, map[string]bool{}
	for i, row := range s.Sources {
		switch {
		case slugs[row.Slug]:
			return fmt.Errorf("source %s: slug %w", row.Slug, errSourceRepeated)
		case i > 0 && row.Slug < s.Sources[i-1].Slug:
			return fmt.Errorf("source %s: %w", row.Slug, errSourceOrder)
		case row.Index != "" && indexes[row.Index]:
			return fmt.Errorf("source %s: index %s %w", row.Slug, row.Index, errSourceRepeated)
		}
		slugs[row.Slug] = true
		indexes[row.Index] = true
		if err := row.check(); err != nil {
			return fmt.Errorf("source %s: %w", row.Slug, err)
		}
	}
	prefixes := map[string]bool{}
	for i, root := range s.Roots {
		switch {
		case prefixes[root.Prefix]:
			return fmt.Errorf("root %s: prefix %w", root.Prefix, errSourceRepeated)
		case i > 0 && root.Prefix < s.Roots[i-1].Prefix:
			return fmt.Errorf("root %s: %w", root.Prefix, errSourceOrder)
		}
		prefixes[root.Prefix] = true
		if err := checkPhases(root.Phases); err != nil {
			return fmt.Errorf("root %s: %w", root.Prefix, err)
		}
	}
	return nil
}

func (row Source) check() error {
	switch row.Status {
	case SourceFetched, SourceProseOnly, SourceDuplicate, SourceUnpublished:
	default:
		return fmt.Errorf("status %q %w", row.Status, errSourceValue)
	}
	// The pattern alone would accept 2026-13-40.
	if _, err := time.Parse(time.DateOnly, row.Checked); err != nil {
		return fmt.Errorf("checked %q %w: want YYYY-MM-DD", row.Checked, errSourceValue)
	}
	if err := checkPhases(row.Phases); err != nil {
		return err
	}
	if !sourceProject.MatchString(row.Project) {
		return fmt.Errorf("project %q %w: want %s", row.Project, errSourceValue, sourceProject)
	}
	if row.Index == "" {
		return nil
	}
	if want := FamilySlug(row.Index); row.Slug != want {
		return fmt.Errorf("slug %w: its index %s has the slug %s", errSourceValue, row.Index, want)
	}
	if want := indexProject(row.Index); row.Project != want {
		return fmt.Errorf("project %q %w: its index %s is in the project %q",
			row.Project, errSourceValue, row.Index, want)
	}
	return nil
}

func checkPhases(phases []string) error {
	for _, p := range phases {
		if !sourcePhase.MatchString(p) {
			return fmt.Errorf("phase %q %w: want %s", p, errSourceValue, sourcePhase)
		}
	}
	return nil
}

// indexProject returns the first path segment of an index URL, which is the
// documentation project the family belongs to.
func indexProject(index string) string {
	_, rest, _ := strings.Cut(index, "://")
	_, path, _ := strings.Cut(rest, "/")
	project, _, _ := strings.Cut(path, "/")
	return project
}
