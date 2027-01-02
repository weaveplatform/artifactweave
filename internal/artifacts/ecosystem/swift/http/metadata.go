package swifthttp

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"unicode/utf16"

	"github.com/weaveplatform/artifactweave/internal/platform/httpkit/apierror"
)

const (
	// maxPublishMetadata bounds the metadata part read from a publish form.
	maxPublishMetadata = 64 << 10
	// maxStoredMetadata is the most characters of metadata a release keeps,
	// JFrog 7.184.0's default. It has to stay below model.PropertyValueMax,
	// where the stores cut a value and would leave JSON nobody can read.
	maxStoredMetadata = 900
)

// parseMetadata reads the metadata of a release, which has to be one JSON
// object, as it is published and as it is stored. A
// number stays as it is written: read as a float64, a long one would be stored
// as another.
func parseMetadata(document []byte) (map[string]any, error) {
	var value map[string]any
	dec := json.NewDecoder(bytes.NewReader(document))
	dec.UseNumber()
	if err := dec.Decode(&value); err != nil || value == nil {
		return nil, bad(http.StatusBadRequest, "invalid Swift metadata JSON")
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, bad(http.StatusBadRequest, "invalid Swift metadata JSON")
	}
	return value, nil
}

// storableMetadata writes the metadata of a publish as the release keeps it,
// in at most maxStoredMetadata characters. As captured on JFrog 7.184.0, a
// longer document loses the end of its description, so that it has exactly
// that many characters where they fit, and is refused with 400 when its other
// members alone are too long. A description that is no text cannot be shortened, so a
// document that is too long with it is refused as well [I]. It counts the document without insignificant
// whitespace, in UTF-16 code units as Java counts a string [I].
func storableMetadata(value map[string]any) ([]byte, error) {
	document, err := encodeMetadata(value)
	if err != nil || characters(document) <= maxStoredMetadata {
		return document, err
	}
	text, hasText := value["description"].(string)
	delete(value, "description")
	rest, err := encodeMetadata(value)
	if err != nil {
		return nil, err
	}
	if !hasText || characters(rest) > maxStoredMetadata {
		message := fmt.Sprintf("The 'metadata' part is longer than %d characters", maxStoredMetadata)
		if characters(rest) > maxStoredMetadata {
			message += " even without its description"
		}
		e := apierror.New(http.StatusBadRequest, message)
		e.Title = "Metadata too long"
		return nil, e
	}
	description := []rune(text)
	// The first length that is too long. One character can take several in
	// JSON, so the length is measured on the encoded document.
	tooLong := sort.Search(len(description), func(n int) bool {
		value["description"] = string(description[:n])
		document, err = encodeMetadata(value)
		return err != nil || characters(document) > maxStoredMetadata
	})
	if tooLong == 0 {
		// Not even an empty description fits beside the other members [I].
		return rest, nil
	}
	value["description"] = string(description[:tooLong-1])
	return encodeMetadata(value)
}

// encodeMetadata writes value as compact JSON. It leaves <, > and & as they
// are: escaped for HTML, each would count as six characters.
func encodeMetadata(value map[string]any) ([]byte, error) {
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(value); err != nil {
		return nil, fmt.Errorf("swift: metadata normalization: %w", err)
	}
	return bytes.TrimSuffix(out.Bytes(), []byte("\n")), nil
}

func characters(document []byte) int {
	n := 0
	for _, r := range string(document) {
		n += utf16.RuneLen(r)
	}
	return n
}
