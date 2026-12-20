package capabilityinventory

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

const parityKind = "parity-exception"

// SyncParity names the sync that holds the parity-exception rows to the
// findings of the parity baseline's divergent map.
const SyncParity = "parity"

// The attributes of a parity-exception row: the subject of the operation
// row the finding is about, and the deviation that records a deliberate
// difference.
const (
	attrOperation = "operation"
	attrDeviation = "deviation"
)

// findingSeparator joins a baseline key and a finding in a row's subject.
const findingSeparator = " :: "

var errParityOperation = errors.New("the baseline key is the oracle_key of")

// loadFindings reads the divergent map of the parity baseline under root.
func loadFindings(root string) (map[string][]string, error) {
	var baseline struct {
		Divergent map[string][]string `json:"divergent"`
	}
	if err := readSource(root, BaselinePath, &baseline); err != nil {
		return nil, err
	}
	return baseline.Divergent, nil
}

// syncParity returns file with one row for each finding. A row's subject is
// the baseline key, the separator and the finding, byte for byte. The sync
// rewrites schema and the operation attribute and keeps what a person
// decides. A row whose finding has left the baseline is dropped: a parity
// row has no ID to preserve, and its gap is closed by the change that
// removed the finding.
func syncParity(file KindFile, findings map[string][]string, operations KindFile) (KindFile, error) {
	file.Schema, file.Kind = SchemaVersion, parityKind
	var rows []Row
	for _, key := range slices.Sorted(maps.Keys(findings)) {
		var subjects []string
		for _, op := range operations.Rows {
			// Only a spec operation is compared with the catalogue; an
			// origin: oracle row has the same key and no finding.
			if op.Attrs[attrOracleKey] == key && op.Attrs[attrSpec] != "" {
				subjects = append(subjects, op.Subject)
			}
		}
		if len(subjects) != 1 {
			return file, fmt.Errorf("%w %d operation rows, not one: %s", errParityOperation, len(subjects), key)
		}
		for _, finding := range findings[key] {
			subject := key + findingSeparator + finding
			row := Row{Subject: subject, Runtime: RuntimePartial}
			if i := slices.IndexFunc(file.Rows, func(r Row) bool { return r.Subject == subject }); i >= 0 {
				row = file.Rows[i]
			}
			row.Schema = SchemaDivergent
			if row.Attrs == nil {
				row.Attrs = map[string]string{}
			}
			row.Attrs[attrOperation] = subjects[0]
			rows = append(rows, row)
		}
	}
	slices.SortFunc(rows, func(a, b Row) int { return cmp.Compare(a.Subject, b.Subject) })
	file.Rows = rows
	return file, nil
}

// parityRow applies the rules of a parity-exception row. A deviation is the
// maintainer's classification of a deliberate difference, so it stands only
// on a delivered row, and a delivered row has nothing else to stand on: a
// deviation beside a gap would say the difference is both chosen and owed.
func (v *validator) parityRow(k Kind, subject string, r Row) {
	operation := r.Attrs[attrOperation]
	if !slices.ContainsFunc(v.inv.Files[operationKind].Rows, func(o Row) bool { return o.Subject == operation }) {
		v.report(k.File, subject, "attribute %q names %q, which is not the subject of an operation row", attrOperation, operation)
	}
	deviation, has := r.Attrs[attrDeviation]
	switch {
	case has && r.Runtime != RuntimeDelivered:
		v.report(k.File, subject, "attribute %q is for a delivered row; a row with runtime %s cites a gap", attrDeviation, r.Runtime)
	case !has && r.Runtime == RuntimeDelivered:
		v.report(k.File, subject, "a delivered parity exception names the deviation that records the difference")
	}
	if has && !v.deviations()[deviation] {
		v.report(k.File, subject, "attribute %q names %s, which is not a row of %s", attrDeviation, deviation, RegisterPath)
	}
}

// deviations returns the IDs of the register's rows, read once.
func (v *validator) deviations() map[string]bool {
	if v.register == nil {
		v.register = map[string]bool{}
		if md, err := os.ReadFile(filepath.Join(v.root, filepath.FromSlash(RegisterPath))); err == nil {
			for _, row := range readRegister(md).Live {
				v.register[strings.TrimSpace(row.ID)] = true
			}
		}
	}
	return v.register
}
