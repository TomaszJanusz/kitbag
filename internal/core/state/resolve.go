package state

import (
	"errors"
	"io/fs"
	"path/filepath"
	"strings"

	"github.com/TomaszJanusz/kitbag/internal/platform"
)

const maxSymlinkHops = 40

// resolvePath resolves any symbolic links in path (and its existing parent
// components) through fsys, returning a clean absolute path. Missing trailing
// components are appended lexically without error.
func resolvePath(fsys platform.FS, path string) (string, error) {
	if err := validPath(path); err != nil {
		return "", err
	}
	current := path
	for range maxSymlinkHops {
		next, expanded, err := expandFirstLink(fsys, current)
		if err != nil {
			return "", err
		}
		if !expanded {
			return next, nil
		}
		current = next
	}
	return "", invalid("too many symbolic links in state directory: " + path)
}

func expandFirstLink(fsys platform.FS, path string) (string, bool, error) {
	prefixes := pathPrefixes(path)
	for i, prefix := range prefixes {
		info, err := fsys.Lstat(prefix)
		if errors.Is(err, fs.ErrNotExist) {
			return path, false, nil
		}
		if err != nil {
			return "", false, err
		}
		if info.Mode()&fs.ModeSymlink == 0 {
			continue
		}
		target, err := fsys.ReadLink(prefix)
		if err != nil {
			return "", false, err
		}
		if !filepath.IsAbs(target) {
			target = filepath.Join(filepath.Dir(prefix), target)
		}
		joined := appendSuffix(filepath.Clean(target), prefixes[i+1:])
		return filepath.Clean(joined), true, nil
	}
	return path, false, nil
}

// pathPrefixes returns each non-root ancestor prefix of path in top-down order.
func pathPrefixes(path string) []string {
	var prefixes []string
	for cur := path; ; cur = filepath.Dir(cur) {
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		prefixes = append(prefixes, cur)
	}
	for i, j := 0, len(prefixes)-1; i < j; i, j = i+1, j-1 {
		prefixes[i], prefixes[j] = prefixes[j], prefixes[i]
	}
	return prefixes
}

func appendSuffix(base string, remaining []string) string {
	if len(remaining) == 0 {
		return base
	}
	parts := make([]string, 0, len(remaining)+1)
	parts = append(parts, base)
	for _, p := range remaining {
		parts = append(parts, filepath.Base(p))
	}
	return strings.Join(parts, string(filepath.Separator))
}
