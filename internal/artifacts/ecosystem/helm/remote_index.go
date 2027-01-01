package helm

import (
	"errors"
	"fmt"
	"io"

	"gopkg.in/yaml.v3"
)

// maxIndexBytes is the native route's bound on an upstream's index.yaml.
const maxIndexBytes = 32 << 20

var errIndex = errors.New("helm: not a repository index")

// CheckIndex refuses an upstream's index.yaml that Helm could not load,
// such as the page a proxy answers with 200.
func CheckIndex(r io.Reader, size int64) error {
	if size <= 0 || size > maxIndexBytes {
		return errIndex
	}
	var index Index
	if err := yaml.NewDecoder(io.LimitReader(r, size)).Decode(&index); err != nil {
		return fmt.Errorf("%w: %w", errIndex, err)
	}
	if index.APIVersion != APIVersionV1 || index.Entries == nil {
		return errIndex
	}
	return nil
}
