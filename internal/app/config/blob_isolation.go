package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	blobfs "github.com/weaveplatform/artifactweave/internal/platform/blob/fs"
)

type blobDestination struct {
	configKey string
	backend   BlobBackend
	fsRoot    string
}

func (c Config) blobDestinations(cold bool) []blobDestination {
	section, tier := "blob", c.Blob
	if cold {
		section, tier = "cold_blob", c.ColdBlob
	}
	root, stores := c.BlobDirectories(cold)
	switch tier.Backend {
	case "":
		return nil
	case "mirror":
		out := make([]blobDestination, 0, len(tier.Mirror.Members))
		for _, name := range tier.Mirror.Members {
			member, ok := tier.Stores[name]
			if !ok {
				continue
			}
			key := section + ".mirror.members"
			if storeName.MatchString(name) {
				key = section + ".stores." + name
			}
			out = append(out, blobDestination{
				configKey: key, backend: member.BlobBackend,
				fsRoot: member.FS.RootOr(filepath.Join(stores, name)),
			})
		}
		return out
	default:
		return []blobDestination{{configKey: section, backend: tier.BlobBackend, fsRoot: root}}
	}
}

// ValidateBlobIsolation checks the physical destinations of the two tiers
// before startup. Every active mirror member matters, including read-only
// members, because the tier can still hold references to their bytes.
func (c Config) ValidateBlobIsolation() error {
	hot, cold := c.blobDestinations(false), c.blobDestinations(true)
	if len(hot) == 0 || len(cold) == 0 {
		return nil
	}
	for _, h := range hot {
		for _, a := range cold {
			if err := validateBlobPair(h, a); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateBlobPair(hot, cold blobDestination) error {
	switch {
	case hot.backend.Backend == "fs" && cold.backend.Backend == "fs":
		overlap, err := fsDestinationsOverlap(hot, cold)
		if err != nil {
			return err
		}
		if overlap {
			return fmt.Errorf("%w: %s.fs and %s.fs overlap; configure separate filesystem blob directories",
				ErrInvalidValue, hot.configKey, cold.configKey)
		}
	case hot.backend.Backend == "azure" && cold.backend.Backend == "azure":
		return validateAzureBlobPair(hot, cold)
	case bucketBackend(hot.backend.Backend) && bucketBackend(cold.backend.Backend):
		return validateBucketPair(hot, cold)
	}
	return nil
}

type diskNamespace struct {
	dir string
	// ancestor is the nearest existing directory; tail may not exist yet.
	ancestor os.FileInfo
	tail     string
}

func fsDestinationsOverlap(hot, cold blobDestination) (bool, error) {
	a, err := resolveBlobDirectory(hot)
	if err != nil {
		return false, err
	}
	b, err := resolveBlobDirectory(cold)
	if err != nil {
		return false, err
	}
	if os.SameFile(a.ancestor, b.ancestor) &&
		(directoryContains(a.tail, b.tail) || directoryContains(b.tail, a.tail)) {
		return true, nil
	}
	return directoryContains(a.dir, b.dir) || directoryContains(b.dir, a.dir), nil
}

func resolveBlobDirectory(d blobDestination) (diskNamespace, error) {
	dir, err := filepath.Abs(blobfs.ContentDirectory(d.fsRoot))
	if err == nil {
		var resolved diskNamespace
		resolved, err = resolveDiskNamespace(dir)
		if err == nil {
			return resolved, nil
		}
	}
	// Filesystem errors may include configured paths. The configuration key
	// tells the operator which root to check without echoing its value.
	return diskNamespace{}, fmt.Errorf("%w: cannot resolve %s.fs.root; check the filesystem path and symlinks",
		ErrInvalidValue, d.configKey)
}

func resolveDiskNamespace(dir string) (diskNamespace, error) {
	// A fresh store's directories may not exist; resolve its existing
	// prefixes so it still matches a path spelled through a symlink.
	if _, err := os.Lstat(dir); errors.Is(err, fs.ErrNotExist) {
		parent, leaf := filepath.Dir(dir), filepath.Base(dir)
		if parent == dir {
			return diskNamespace{}, fmt.Errorf("stat filesystem root: %w", err)
		}
		resolved, err := resolveDiskNamespace(parent)
		if err != nil {
			return diskNamespace{}, err
		}
		resolved.dir = filepath.Join(resolved.dir, leaf)
		resolved.tail = filepath.Join(resolved.tail, leaf)
		return resolved, nil
	} else if err != nil {
		return diskNamespace{}, fmt.Errorf("inspect filesystem namespace: %w", err)
	}
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return diskNamespace{}, fmt.Errorf("resolve filesystem namespace: %w", err)
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return diskNamespace{}, fmt.Errorf("inspect resolved filesystem namespace: %w", err)
	}
	return diskNamespace{dir: resolved, ancestor: info, tail: "."}, nil
}

func directoryContains(parent, child string) bool {
	rel, err := filepath.Rel(parent, child)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
