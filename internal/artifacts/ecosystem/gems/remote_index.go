package gems

import (
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"io"
	"strings"
)

// marshalHeader opens every document Ruby's Marshal 4.8 writes.
const marshalHeader = "\x04\x08"

// RemoteIndexPath reports whether p is an index file a remote repository
// fetches at its storage path. names is not one: JFrog 7.184.0 refuses it
// there, with the path's 404.
func RemoteIndexPath(p string) bool { return DerivedPath(p) && p != "names" }

// CheckIndex refuses an upstream's copy of the index file at p that
// RubyGems could not read, such as the page a proxy answers with 200.
func CheckIndex(p string, r io.Reader, size int64) error {
	if size <= 0 || size > MaxIndexBytes {
		return invalidIndex("size")
	}
	b, err := io.ReadAll(io.LimitReader(r, size))
	if err != nil {
		return invalidIndex(err.Error())
	}
	info, isInfo := strings.CutPrefix(p, "info/")
	switch {
	case p == "versions":
		_, err = ParseCompactVersions(b)
		return err
	case isInfo:
		_, err = ParseCompactInfo(info, b)
		return err
	}
	var z io.ReadCloser
	if strings.HasPrefix(p, "quick/") {
		z, err = zlib.NewReader(bytes.NewReader(b))
	} else {
		z, err = gzip.NewReader(bytes.NewReader(b))
	}
	if err != nil {
		return invalidIndex(err.Error())
	}
	defer z.Close()
	head := make([]byte, len(marshalHeader))
	if _, err := io.ReadFull(z, head); err != nil || string(head) != marshalHeader {
		return invalidIndex("not a Ruby Marshal 4.8 document")
	}
	return nil
}
