package wire

import (
	"encoding/json"
	"errors"
	"fmt"
)

// OIDCGroupPatterns is an identity mapping's ordered groups_patterns list.
type OIDCGroupPatterns []string

var errNullPattern = errors.New("must be a non-null string")

// UnmarshalJSON identifies the offending index even when the generated HTTP
// binder encounters a non-string before the mapping reaches validation.
func (p *OIDCGroupPatterns) UnmarshalJSON(data []byte) error {
	var elements []json.RawMessage
	if err := json.Unmarshal(data, &elements); err != nil {
		return fmt.Errorf("groups_patterns: %w", err)
	}
	if elements == nil {
		*p = nil
		return nil
	}
	patterns := make(OIDCGroupPatterns, len(elements))
	for i, element := range elements {
		if string(element) == "null" {
			return fmt.Errorf("groups_patterns[%d] %w", i, errNullPattern)
		}
		if err := json.Unmarshal(element, &patterns[i]); err != nil {
			return fmt.Errorf("groups_patterns[%d] must be a string: %w", i, err)
		}
	}
	*p = patterns
	return nil
}
