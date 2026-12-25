package apply

import (
	"cmp"
	"errors"
	"io/fs"
	"path/filepath"

	"github.com/TomaszJanusz/kitbag/internal/core/plan"
	"github.com/TomaszJanusz/kitbag/internal/core/state"
	"github.com/TomaszJanusz/kitbag/internal/platform"
)

const (
	privateDir     fs.FileMode = 0o700
	privateFile    fs.FileMode = 0o600
	executableBits fs.FileMode = 0o111
)

func mutate(fsys platform.FS, s state.Step, op plan.Operation, kept fs.FileMode) error {
	if s.Action == "output" {
		if err := stage(fsys, s, op, kept); err != nil {
			return err
		}
	}
	if err := checkSource(fsys, op); err != nil {
		return err
	}
	if s.From != "" {
		if err := check(fsys, s.From, *s.Restored); err != nil {
			return err
		}
	}
	// Recheck after staging (which may take time) and immediately before rename.
	if err := check(fsys, s.Path, s.Before); err != nil {
		return err
	}
	if err := moveAside(fsys, s, op); err != nil {
		return err
	}
	if err := install(fsys, s); err != nil {
		return err
	}
	// Owned output that the repository reproduces is deleted only once replaced.
	return cleanStage(fsys, s.Discard)
}

func install(fsys platform.FS, s state.Step) error {
	if s.Action != "output" && s.Action != "restore" {
		return nil
	}
	if err := check(fsys, s.Path, state.Entry{}); err != nil {
		return err
	}
	switch {
	case s.Action == "output":
		return fsys.Rename(s.Stage, s.Path)
	case s.From != "":
		return moveEntry(fsys, s.From, s.Path, s.Restored.Hash, "", restoreStagePath(s))
	default:
		return fsys.Link(s.Restored.Link, s.Path)
	}
}

func stage(fsys platform.FS, s state.Step, op plan.Operation, kept fs.FileMode) error {
	if err := check(fsys, s.Stage, state.Entry{}); err != nil {
		return err
	}
	if err := fsys.MkdirAll(filepath.Dir(s.Stage), privateDir); err != nil {
		return err
	}
	if s.After.Kind == state.Link {
		return fsys.Link(s.After.SourcePath, s.Stage)
	}
	if err := stageBytes(fsys, s, op, kept); err != nil {
		return err
	}
	got, err := plan.HashTree(fsys, s.Stage)
	if err != nil {
		return err
	}
	if got != s.After.WrittenHash {
		return errChanged()
	}
	return checkSource(fsys, op)
}

func copyTree(fsys platform.FS, source, dest string) error {
	entry, err := plan.Inspect(fsys, source)
	if err != nil {
		return err
	}
	if entry.Kind == "file" {
		data, readErr := fsys.ReadFile(source)
		if readErr != nil {
			return readErr
		}
		info, statErr := fsys.Lstat(source)
		if statErr != nil {
			return statErr
		}
		return fsys.WriteAtomic(dest, data, privateFile|(info.Mode().Perm()&executableBits))
	}
	if entry.Kind != "directory" {
		return errChanged()
	}
	if err = fsys.MkdirAll(dest, privateDir); err != nil {
		return err
	}
	children, err := fsys.ReadDir(source)
	if err != nil {
		return err
	}
	for _, child := range children {
		if err = copyTree(fsys, filepath.Join(source, child.Name()), filepath.Join(dest, child.Name())); err != nil {
			return err
		}
	}
	return nil
}

// removeStage removes only the transaction's reserved, previously absent tree.
// It never follows links. User destinations and retained backups are not deleted.
func removeStage(fsys platform.FS, path string) error {
	info, err := fsys.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.IsDir() {
		children, readErr := fsys.ReadDir(path)
		if readErr != nil {
			return readErr
		}
		for _, child := range children {
			if err = removeStage(fsys, filepath.Join(path, child.Name())); err != nil {
				return err
			}
		}
	}
	return fsys.Remove(path)
}

func stageBytes(fsys platform.FS, s state.Step, op plan.Operation, kept fs.FileMode) error {
	if op.Kind != plan.Materialize {
		perm, err := outputPerm(fsys, s.Path, kept)
		if err != nil {
			return err
		}
		return fsys.WriteAtomic(s.Stage, op.Desired.Content, perm)
	}
	return copyTree(fsys, s.After.SourcePath, s.Stage)
}

// outputPerm keeps the mode of an existing regular file that rendered or merged
// output replaces, for example a 0644 CLAUDE.md, including one just backed up
// (kept); new output is private.
func outputPerm(fsys platform.FS, path string, kept fs.FileMode) (fs.FileMode, error) {
	info, err := fsys.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return cmp.Or(kept, privateFile), nil
	}
	if err != nil {
		return 0, err
	}
	if !info.Mode().IsRegular() {
		return privateFile, nil
	}
	return info.Mode().Perm(), nil
}

func moveAside(fsys platform.FS, s state.Step, op plan.Operation) error {
	if op.Kind == plan.Backup {
		if err := backupAvailable(fsys, s.Path); err != nil {
			return err
		}
	}
	aside := cmp.Or(s.Backup, s.Discard)
	if aside == "" {
		return nil
	}
	if filepath.Dir(aside) != filepath.Dir(s.Path) {
		// Create private parent directories for adoption moves and state recovery storage.
		if err := fsys.MkdirAll(filepath.Dir(aside), privateDir); err != nil {
			return err
		}
	}
	if err := check(fsys, aside, state.Entry{}); err != nil {
		return err
	}
	return moveEntry(fsys, s.Path, aside, s.Before.Hash, oldStagePath(s), aside+".kitbag-stage")
}

func oldStagePath(s state.Step) string {
	return s.Path + ".kitbag-stage." + s.ID + "-old"
}

func restoreStagePath(s state.Step) string {
	return s.Path + ".kitbag-stage." + s.ID + "-restore"
}
