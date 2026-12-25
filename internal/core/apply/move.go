package apply

import (
	"errors"
	"io/fs"
	"path/filepath"

	"github.com/TomaszJanusz/kitbag/internal/core/plan"
	"github.com/TomaszJanusz/kitbag/internal/core/state"
	"github.com/TomaszJanusz/kitbag/internal/platform"
)

func recoveryDir(stateDir string) string {
	return filepath.Join(stateDir, state.RecoveryDirectory)
}

func recoveryPath(stateDir, id string) string {
	return filepath.Join(recoveryDir(stateDir), id)
}

func isRecoveryPath(path string, stateDirs []string) bool {
	if path == "" {
		return false
	}
	dir := filepath.Dir(path)
	for _, stateDir := range stateDirs {
		if stateDir != "" && dir == recoveryDir(stateDir) {
			return true
		}
	}
	return false
}

// moveEntry renames src to dst, falling back to a hash-verified staged copy
// when src and dst live on different filesystems. When srcStage is non-empty,
// src is atomically moved aside on its own filesystem before deletion so the
// destination path is never left half-deleted on interruption.
func moveEntry(fsys platform.FS, src, dst, expectedHash, srcStage, dstStage string) error {
	err := fsys.Rename(src, dst)
	if err == nil || !errors.Is(err, platform.ErrCrossDevice) {
		return err
	}
	if err = stageCopyEntry(fsys, src, dstStage, expectedHash); err != nil {
		return err
	}
	if err = fsys.Rename(dstStage, dst); err != nil {
		return err
	}
	if srcStage != "" {
		if err = fsys.Rename(src, srcStage); err != nil {
			return err
		}
		return removeStage(fsys, srcStage)
	}
	return removeStage(fsys, src)
}

func stageCopyEntry(fsys platform.FS, src, dstStage, expectedHash string) error {
	if err := check(fsys, dstStage, state.Entry{}); err != nil {
		return err
	}
	if err := copyEntryPreserve(fsys, src, dstStage); err != nil {
		return err
	}
	got, err := plan.HashTree(fsys, dstStage)
	if err != nil {
		return err
	}
	if got != expectedHash {
		return errChanged()
	}
	return nil
}

// copyEntryPreserve copies a regular file or directory tree while keeping file
// permission bits intact for recovery and revert across filesystems.
func copyEntryPreserve(fsys platform.FS, src, dst string) error {
	entry, err := plan.Inspect(fsys, src)
	if err != nil {
		return err
	}
	info, err := fsys.Lstat(src)
	if err != nil {
		return err
	}
	if entry.Kind == "file" {
		return copyFilePreserve(fsys, src, dst, info.Mode().Perm())
	}
	if entry.Kind != "directory" {
		return errChanged()
	}
	return copyDirPreserve(fsys, src, dst, info.Mode().Perm()|privateDir)
}

func copyFilePreserve(fsys platform.FS, src, dst string, perm fs.FileMode) error {
	data, err := fsys.ReadFile(src)
	if err != nil {
		return err
	}
	return fsys.WriteAtomic(dst, data, perm)
}

func copyDirPreserve(fsys platform.FS, src, dst string, perm fs.FileMode) error {
	if err := fsys.MkdirAll(dst, perm); err != nil {
		return err
	}
	children, err := fsys.ReadDir(src)
	if err != nil {
		return err
	}
	for _, child := range children {
		if err = copyEntryPreserve(fsys, filepath.Join(src, child.Name()), filepath.Join(dst, child.Name())); err != nil {
			return err
		}
	}
	return nil
}

// pruneRecovery deletes expired recovery entries under <stateDir>/backups that
// are no longer referenced by retained history, original backups or a pending
// step. Matching by entry name (step ID) keeps references valid even if the
// state directory was moved or symlinked under a new spelling. User backups
// outside stateDir are never touched.
func pruneRecovery(fsys platform.FS, stateDir string, db state.Database) error {
	dir := recoveryDir(stateDir)
	entries, err := fsys.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	keepNames := referencedRecoveryNames(db)
	for _, entry := range entries {
		if keepNames[entry.Name()] {
			continue
		}
		if err = removeStage(fsys, filepath.Join(dir, entry.Name())); err != nil {
			return err
		}
	}
	return nil
}

func referencedRecoveryNames(db state.Database) map[string]bool {
	keep := map[string]bool{}
	for _, entry := range db.History {
		addRecoveryNames(keep, entry.Changes)
	}
	addRecoveryNames(keep, db.Backups)
	if db.Pending != nil {
		addRecoveryPathName(keep, db.Pending.Backup)
		addRecoveryPathName(keep, db.Pending.From)
	}
	return keep
}

func addRecoveryNames(keep map[string]bool, changes []state.Change) {
	for _, change := range changes {
		if change.Previous != nil {
			addRecoveryPathName(keep, change.Previous.BackupPath)
		}
	}
}

func addRecoveryPathName(keep map[string]bool, path string) {
	if path != "" && filepath.Base(filepath.Dir(path)) == state.RecoveryDirectory {
		keep[filepath.Base(path)] = true
	}
}
