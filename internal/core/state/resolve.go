package state

import (
	"errors"
	"io/fs"
	"path/filepath"
	"strings"

	"github.com/TomaszJanusz/kitbag/internal/platform"
)

const maxSymlinkHops = 40

// resolvePath resolves symbolic links in path component by component through
// fsys (matching filepath.EvalSymlinks semantics, so ".." is applied after
// expanding preceding symlinks rather than collapsed lexically). Missing
// trailing components are kept verbatim.
func resolvePath(fsys platform.FS, path string) (string, error) {
	if err := validPath(path); err != nil {
		return "", err
	}
	resolved, parts := splitRootAndParts(path)
	hops := 0
	for len(parts) > 0 {
		part := parts[0]
		parts = parts[1:]
		var err error
		resolved, parts, hops, err = stepResolve(fsys, resolved, part, parts, hops, path)
		if err != nil {
			return "", err
		}
	}
	return filepath.Clean(resolved), nil
}

func stepResolve(fsys platform.FS, resolved, part string, rest []string, hops int, orig string) (string, []string, int, error) {
	if part == "" || part == "." {
		return resolved, rest, hops, nil
	}
	if part == ".." {
		return filepath.Dir(resolved), rest, hops, nil
	}
	candidate := filepath.Join(resolved, part)
	info, err := fsys.Lstat(candidate)
	if errors.Is(err, fs.ErrNotExist) {
		return candidate, rest, hops, nil
	}
	if err != nil {
		return "", nil, hops, err
	}
	if info.Mode()&fs.ModeSymlink == 0 {
		return candidate, rest, hops, nil
	}
	return followSymlink(fsys, resolved, candidate, rest, hops, orig)
}

func followSymlink(fsys platform.FS, resolved, candidate string, rest []string, hops int, orig string) (string, []string, int, error) {
	hops++
	if hops > maxSymlinkHops {
		return "", nil, hops, invalid("too many symbolic links in state directory: " + orig)
	}
	target, err := fsys.ReadLink(candidate)
	if err != nil {
		return "", nil, hops, err
	}
	nextResolved := resolved
	var targetParts []string
	if filepath.IsAbs(target) {
		nextResolved, targetParts = splitRootAndParts(target)
	} else {
		targetParts = splitRelativeParts(target)
	}
	nextParts := make([]string, 0, len(targetParts)+len(rest))
	nextParts = append(nextParts, targetParts...)
	nextParts = append(nextParts, rest...)
	return nextResolved, nextParts, hops, nil
}

func splitRootAndParts(path string) (string, []string) {
	vol := filepath.VolumeName(path)
	sep := string(filepath.Separator)
	root := vol + sep
	trimmed := strings.TrimPrefix(path[len(vol):], sep)
	return root, splitRelativeParts(trimmed)
}

func splitRelativeParts(path string) []string {
	if path == "" {
		return nil
	}
	return strings.Split(filepath.ToSlash(path), "/")
}
