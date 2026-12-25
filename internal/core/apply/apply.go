package apply

import (
	"errors"
	"fmt"
	"io/fs"
	"strings"

	"github.com/TomaszJanusz/kitbag/internal/core/plan"
	"github.com/TomaszJanusz/kitbag/internal/core/state"
	"github.com/TomaszJanusz/kitbag/internal/platform"
)

func errUsage() error { return fmt.Errorf("invalid apply options: %w", fs.ErrInvalid) }

// Execute applies p inside a live state session. Recover must precede planning;
// a pending transaction or mismatched force authorization rejects this plan.
// An error stops execution immediately; reload/recover/replan before retrying.
func Execute(fsys platform.FS, session *state.Session, p plan.Plan, options Options) (Result, error) {
	result := Result{}
	if err := validateOptions(p, options); err != nil {
		return result, err
	}
	db, err := session.Load()
	if err != nil {
		return result, err
	}
	if db.Pending != nil || p.PlanSchema != plan.SchemaVersion {
		return result, errUsage()
	}
	stateDir, err := validateStorage(session, p)
	if err != nil {
		return result, err
	}
	freshState := isEmptyState(db)
	result, err = executeOperations(fsys, session, &db, p, options, stateDir)
	if err == nil && !freshState {
		pruneAfterApply(fsys, session, stateDir, &db, &result)
	}
	return result, err
}

func isEmptyState(db state.Database) bool {
	return len(db.Targets) == 0 && len(db.History) == 0 && len(db.Backups) == 0
}

func pruneAfterApply(fsys platform.FS, session *state.Session, stateDir string, db *state.Database, result *Result) {
	if err := finishRecoveryPrune(fsys, session, stateDir, db, result.Changed); err != nil {
		result.Warnings = append(result.Warnings, Diagnostic{Path: recoveryDir(stateDir), Message: err.Error()})
	}
}

func validateOptions(p plan.Plan, options Options) error {
	if options.Now == nil || options.Now().IsZero() || p.Force != options.Force {
		return errUsage()
	}
	_, err := ResolveMode("", options.Mode, "", "", "")
	return err
}

func executeOperations(fsys platform.FS, session *state.Session, db *state.Database, p plan.Plan, options Options, stateDir string) (Result, error) {
	result := Result{}
	blocked := map[string]bool{}
	// Modes of regular files that a backup moved aside, kept by their output.
	modes := map[string]fs.FileMode{}
	group := ""
	for _, op := range p.Operations {
		if op.Kind == plan.Skip {
			result.skip(op)
			continue
		}
		if blocked[op.Path] {
			continue
		}
		recordBackupMode(fsys, op, modes)
		err := executeStep(fsys, session, db, op, options, &group, modes[op.Path], stateDir)
		if errors.Is(err, errChanged()) && db.Pending == nil {
			result.Conflicts = append(result.Conflicts, Diagnostic{op.Path, err.Error()})
			blocked[op.Path] = true
			continue
		}
		if err != nil {
			return result, fmt.Errorf("apply %s: %w", op.Path, err)
		}
		result.Changed = append(result.Changed, op)
	}
	return result, nil
}

func recordBackupMode(fsys platform.FS, op plan.Operation, modes map[string]fs.FileMode) {
	if op.Kind != plan.Backup {
		return
	}
	if info, err := fsys.Lstat(op.Path); err == nil && info.Mode().IsRegular() {
		modes[op.Path] = info.Mode().Perm()
	}
}

func finishRecoveryPrune(fsys platform.FS, session *state.Session, stateDir string, db *state.Database, changed []plan.Operation) error {
	if len(changed) == 0 || db.Pending != nil {
		return nil
	}
	saved, err := session.Load()
	if err != nil {
		return fmt.Errorf("reload state for recovery prune: %w", err)
	}
	if err = pruneRecovery(fsys, stateDir, saved); err != nil {
		return fmt.Errorf("prune recovery backups: %w", err)
	}
	return nil
}

// changedError has value equality, allowing errors.Is without global sentinels.
type changedError struct{}

func (changedError) Error() string { return "precondition changed; skipped as conflict" }
func errChanged() error            { return changedError{} }

func (r *Result) skip(op plan.Operation) {
	d := Diagnostic{op.Path, op.Warning}
	if op.Classification == plan.Conflict || op.Classification == plan.UnmanagedObstacle {
		if strings.Contains(op.Warning, "instance directory") {
			r.Warnings = append(r.Warnings, d)
		} else {
			r.Conflicts = append(r.Conflicts, d)
		}
	} else {
		r.Warnings = append(r.Warnings, d)
	}
}

func check(fsys platform.FS, path string, expected state.Entry) error {
	current, err := plan.Inspect(fsys, path)
	if err != nil {
		return fmt.Errorf("%w: %w", errChanged(), err)
	}
	if current != expected {
		return errChanged()
	}
	return nil
}

// executeStep runs one operation. All journal entries of one Execute share the
// first step's ID as their plan group, which revert undoes as a unit. A nonzero
// kept mode is that of a regular file an earlier backup step moved aside.
func executeStep(fsys platform.FS, session *state.Session, db *state.Database, op plan.Operation, options Options, group *string, kept fs.FileMode, stateDir string) error {
	if err := checkOperation(fsys, op); err != nil {
		return err
	}
	if op.Kind == plan.Record || op.Kind == plan.Release {
		if err := metadata(db, op); err != nil {
			return err
		}
		return session.Save(*db)
	}
	step, err := prepareStep(fsys, db, op, options, *group, stateDir)
	if err != nil {
		return err
	}
	*group = step.Plan
	db.Pending = step
	if err = session.Save(*db); err != nil {
		return err
	}
	if err = mutate(fsys, *step, op, kept); err != nil {
		if errors.Is(err, errChanged()) {
			return cancelUnstarted(fsys, session, db, err)
		}
		return err
	}
	return finish(session, db)
}

// metadata applies an ownership-only operation. Revert records exactly the
// journaled ownership; Release forgets a target without touching its entry.
func metadata(db *state.Database, op plan.Operation) error {
	switch {
	case op.Kind == plan.Release:
		release(db, op.Path)
	case op.Restore != nil && op.Restore.Owner != nil:
		record(db, *op.Restore.Owner)
	case op.Desired != nil:
		record(db, desiredTarget(*op.Desired, existingKind(db, op.Path)))
	default:
		return errUsage()
	}
	return nil
}

func checkSource(fsys platform.FS, op plan.Operation) error {
	if op.Desired != nil && op.Desired.InstanceDir != "" {
		info, err := fsys.Lstat(op.Desired.InstanceDir)
		if err != nil || !info.IsDir() {
			return errChanged()
		}
	}
	if op.Desired == nil || op.Desired.SourcePath == "" {
		return nil
	}
	got, err := plan.Inspect(fsys, op.Desired.SourcePath)
	if err != nil || got.Kind == "link" || got.Hash != op.Desired.SourceHash {
		return errChanged()
	}
	return nil
}

func cancelUnstarted(fsys platform.FS, session *state.Session, db *state.Database, cause error) error {
	s := db.Pending
	for _, aside := range []string{s.Backup, s.Discard} {
		if aside == "" {
			continue
		}
		if err := check(fsys, aside, state.Entry{}); err != nil {
			return cause
		}
	}
	if err := cleanScratch(fsys, *s, false); err != nil {
		return errors.Join(cause, err)
	}
	db.Pending = nil
	if err := session.Save(*db); err != nil {
		return errors.Join(cause, err)
	}
	return cause
}

func checkOperation(fsys platform.FS, op plan.Operation) error {
	if op.Expected == nil {
		return errUsage()
	}
	if op.Kind == plan.Backup {
		if err := backupAvailable(fsys, op.Path); err != nil {
			return err
		}
	}
	if err := check(fsys, op.Path, *op.Expected); err != nil {
		return err
	}
	if op.Restore != nil && op.Restore.Backup != "" {
		if err := check(fsys, op.Restore.Backup, op.Restore.Entry); err != nil {
			return err
		}
	}
	return checkSource(fsys, op)
}
