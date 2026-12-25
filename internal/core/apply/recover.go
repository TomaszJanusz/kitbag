package apply

import (
	"cmp"
	"fmt"
	"path/filepath"

	"github.com/TomaszJanusz/kitbag/internal/core/plan"
	"github.com/TomaszJanusz/kitbag/internal/core/state"
	"github.com/TomaszJanusz/kitbag/internal/platform"
)

// Recover reconciles a pending step before loading state and building a new plan,
// inside the same lock. Complete outputs acquire ownership; incomplete outputs
// restore the old destination. Changed external content causes a conflict error.
func Recover(fsys platform.FS, session *state.Session) error {
	db, err := session.Load()
	if err != nil || db.Pending == nil {
		return err
	}
	stateDirs, err := sessionStateDirs(session)
	if err != nil {
		return err
	}
	s := *db.Pending
	if len(stateDirs) > 0 {
		s = resolvePendingRecovery(s, stateDirs[0])
	}
	current, err := plan.Inspect(fsys, s.Path)
	if err != nil {
		return err
	}
	if stepComplete(s, current) {
		return completeRecovery(fsys, session, &db, s, stateDirs)
	}
	if err = rollback(fsys, s, current, stateDirs); err != nil {
		return err
	}
	db.Pending = nil
	return session.Save(db)
}

// resolvePendingRecovery maps a recovery Backup/From path to the current
// resolved recovery directory by step ID so recovery still works if the state
// directory was moved or symlinked after Pending was written.
func resolvePendingRecovery(s state.Step, resolvedStateDir string) state.Step {
	if s.Action == "output" && s.Previous != nil && s.Backup != "" && filepath.Base(filepath.Dir(s.Backup)) == state.RecoveryDirectory {
		s.Backup = recoveryPath(resolvedStateDir, filepath.Base(s.Backup))
	}
	if s.Action == "restore" && s.From != "" && filepath.Base(filepath.Dir(s.From)) == state.RecoveryDirectory {
		s.From = recoveryPath(resolvedStateDir, filepath.Base(s.From))
	}
	return s
}

func sessionStateDirs(session *state.Session) ([]string, error) {
	logical, err := session.Directory()
	if err != nil {
		return nil, err
	}
	resolved, err := session.ResolvedDirectory()
	if err != nil {
		return nil, err
	}
	if resolved == logical {
		return []string{resolved}, nil
	}
	return []string{resolved, logical}, nil
}

func stepComplete(s state.Step, current state.Entry) bool {
	switch s.Action {
	case "output":
		return matches(current, *s.After)
	case "restore":
		return current == *s.Restored
	default:
		return current.Kind == ""
	}
}

func completeRecovery(fsys platform.FS, session *state.Session, db *state.Database, s state.Step, stateDirs []string) error {
	if err := cleanScratch(fsys, s, true); err != nil {
		return err
	}
	if s.Action == "restore" && isRecoveryPath(s.From, stateDirs) {
		if err := cleanStage(fsys, s.From); err != nil {
			return err
		}
	}
	return finish(session, db)
}

func rollback(fsys platform.FS, s state.Step, current state.Entry, stateDirs []string) error {
	if current != s.Before && current.Kind != "" {
		return fmt.Errorf("recover %s: %w", s.Path, errChanged())
	}
	if current.Kind == "" && s.Before.Kind != "" {
		if err := putBack(fsys, s); err != nil {
			return err
		}
	} else if current == s.Before {
		if err := cleanOrphanedBackup(fsys, s, stateDirs); err != nil {
			return err
		}
	}
	return cleanScratch(fsys, s, false)
}

// cleanOrphanedBackup removes an orphaned cross-device copy when the original
// destination never moved: either under state recovery storage, or an adoption
// move copy in skills-before-kitbag whose hash still matches s.Before. The
// adoption copy is atomically renamed to its staging sibling before deletion so
// a second interruption during removal cannot leave a half-deleted directory at
// s.Backup.
func cleanOrphanedBackup(fsys platform.FS, s state.Step, stateDirs []string) error {
	if s.Backup == "" {
		return nil
	}
	if isRecoveryPath(s.Backup, stateDirs) {
		return cleanStage(fsys, s.Backup)
	}
	if s.Action != "backup" || filepath.Dir(s.Backup) == filepath.Dir(s.Path) || check(fsys, s.Backup, s.Before) != nil {
		return nil
	}
	staged := s.Backup + ".kitbag-stage"
	if err := cleanStage(fsys, staged); err != nil {
		return err
	}
	if err := fsys.Rename(s.Backup, staged); err != nil {
		return err
	}
	return removeStage(fsys, staged)
}

// putBack restores the entry moved aside (backup or discard) to its destination.
// Any leftover cross-device restore staging from an earlier interrupted recovery
// is cleaned first so rollback remains idempotent across repeated interruptions.
func putBack(fsys platform.FS, s state.Step) error {
	aside := cmp.Or(s.Backup, s.Discard)
	if err := check(fsys, aside, s.Before); err != nil {
		return err
	}
	if err := check(fsys, s.Path, state.Entry{}); err != nil {
		return err
	}
	if err := cleanStage(fsys, restoreStagePath(s)); err != nil {
		return err
	}
	return moveEntry(fsys, aside, s.Path, s.Before.Hash, "", restoreStagePath(s))
}

func cleanScratch(fsys platform.FS, s state.Step, includeDiscard bool) error {
	paths := []string{s.Stage, restoreStagePath(s)}
	if s.Backup != "" {
		paths = append(paths, s.Backup+".kitbag-stage")
	}
	if includeDiscard {
		paths = append(paths, s.Discard, oldStagePath(s))
	} else if s.Discard != oldStagePath(s) {
		paths = append(paths, oldStagePath(s))
	}
	for _, reserved := range paths {
		if err := cleanStage(fsys, reserved); err != nil {
			return err
		}
	}
	return nil
}

func cleanStage(fsys platform.FS, path string) error {
	if path == "" {
		return nil
	}
	// Refuse unsafe parents before descending into the reserved staging tree.
	if _, err := plan.Inspect(fsys, path); err != nil {
		return err
	}
	return removeStage(fsys, path)
}

func matches(entry state.Entry, t state.Target) bool {
	if t.Kind == state.Link {
		return entry.Kind == "link" && entry.Link == t.SourcePath
	}
	return (entry.Kind == "file" || entry.Kind == "directory") && entry.Hash == t.WrittenHash
}

func finish(session *state.Session, db *state.Database) error {
	s := db.Pending
	switch {
	case s.After != nil && !s.Release:
		record(db, *s.After)
	case s.Action != "backup":
		release(db, s.Path)
	}
	db.History = append(db.History, state.AppliedPlan{ID: s.ID, Plan: s.Plan, AppliedAt: s.At, Changes: []state.Change{{Path: s.Path, Previous: journalPrevious(*s)}}})
	db.Pending = nil
	return session.Save(*db)
}

func journalPrevious(s state.Step) *state.Previous {
	if s.Before.Kind == "" {
		return nil
	}
	kind := state.Copy
	hash := s.Before.Hash
	if s.Previous != nil && (s.Previous.Kind == state.Link) != (s.Before.Kind == "link") {
		s.Previous = nil
	}
	if s.Previous != nil {
		kind = s.Previous.Kind
		hash = s.Previous.WrittenHash
	}
	if s.Before.Kind == "link" {
		return &state.Previous{Kind: state.Link, WrittenHash: linkHash(hash, s.Before.Link), LinkTarget: s.Before.Link, Managed: s.Previous}
	}
	return &state.Previous{Kind: kind, WrittenHash: hash, BackupPath: s.Backup, Managed: s.Previous}
}

func linkHash(hash, link string) string {
	if hash != "" {
		return hash
	}
	return plan.HashBytes([]byte(link))
}
