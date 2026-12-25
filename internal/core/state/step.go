package state

import (
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// AsideDirectory names the directory that holds real skill directories moved
// out of the way by an explicit adoption.
const AsideDirectory = "skills-before-kitbag"

// RecoveryDirectory names the subdirectory under KitBag's state directory that
// holds previous versions of replaced owned outputs for kitbag revert, outside
// every agent root.
const RecoveryDirectory = "backups"

// recoveryTimeLayout matches apply.BackupTimeLayout: UTC, nanosecond precision.
const recoveryTimeLayout = "20060102T150405.000000000Z"

// IsRecoveryBackup reports whether path has the shape of an internal state
// recovery entry: <...>/backups/<UTC time>-<seq>. Sibling backups
// (<name>.before-kitbag.<id>) and adoption moves
// (~/.agents/skills-before-kitbag/...) never match, even when a managed target
// lives inside a user directory named "backups".
func IsRecoveryBackup(path string) bool {
	if path == "" || filepath.Base(filepath.Dir(path)) != RecoveryDirectory {
		return false
	}
	return isRecoveryStepID(filepath.Base(path))
}

func isRecoveryStepID(name string) bool {
	ts, seq, ok := strings.Cut(name, "-")
	if !ok || seq == "" || len(ts) != len(recoveryTimeLayout) {
		return false
	}
	if _, err := time.Parse(recoveryTimeLayout, ts); err != nil {
		return false
	}
	for i := range len(seq) {
		if seq[i] < '0' || seq[i] > '9' {
			return false
		}
	}
	return true
}

func validateStep(s *Step, stateDirs []string) error {
	if s == nil {
		return nil
	}
	if err := validPath(s.Path); err != nil {
		return err
	}
	if s.ID == "" || s.At.IsZero() {
		return invalid("pending step ID or time")
	}
	if err := validateStepAction(s); err != nil {
		return err
	}
	if err := validateEntry(s.Before); err != nil {
		return err
	}
	if err := validateStepPaths(s, stateDirs); err != nil {
		return err
	}
	return validateStepTargets(s)
}

func validateStepAction(s *Step) error {
	valid := false
	switch s.Action {
	case "output":
		valid = s.After != nil && s.Stage != "" && noRestore(s)
	case "remove", "backup":
		valid = s.After == nil && s.Stage == "" && noRestore(s) && !s.Release
	case "restore":
		valid = validRestore(s)
	}
	if !valid {
		return invalid("pending step action or its metadata")
	}
	return validateAside(s)
}

func noRestore(s *Step) bool { return s.Restored == nil && s.From == "" }

// validRestore requires the restored entry, and a backup to rename exactly
// when that entry is not a link (which is recreated from its text).
func validRestore(s *Step) bool {
	r := s.Restored
	return r != nil && s.Stage == "" && !s.Release && validEntry(*r) && r.Kind != "" && (s.From == "") == (r.Kind == "link")
}

// validateAside requires exactly one place for an existing entry: a backup,
// or (never for a backup step) a discard sibling.
func validateAside(s *Step) error {
	asides := 0
	for _, aside := range []string{s.Backup, s.Discard} {
		if aside != "" {
			asides++
		}
	}
	switch {
	case s.Action == "backup" && s.Discard != "":
		return invalid("pending backup cannot discard")
	case (s.Before.Kind != "") != (asides == 1) || asides > 1:
		return invalid("pending backup missing or ambiguous")
	}
	return nil
}

func validateStepTargets(s *Step) error {
	for _, t := range []*Target{s.After, s.Previous} {
		if t == nil {
			continue
		}
		if err := validateTarget(*t); err != nil {
			return err
		}
		if t.Path != s.Path {
			return invalid("pending target path disagrees")
		}
	}
	// A link is journaled by its exact text, so discarding an unowned one loses nothing.
	if s.Discard != "" && s.Previous == nil && s.Before.Kind != "link" {
		return invalid("pending discard of unowned entry")
	}
	return nil
}

func validateStepPaths(s *Step, stateDirs []string) error {
	for _, item := range []struct{ path, prefix string }{{s.Stage, s.Path + ".kitbag-stage."}, {s.Discard, s.Path + ".kitbag-stage."}, {s.Backup, s.Path + ".before-kitbag."}} {
		if err := validateStepPath(s, item.path, item.prefix, stateDirs); err != nil {
			return err
		}
	}
	if s.Stage != "" && s.Stage == s.Discard {
		return invalid("pending stage and discard overlap")
	}
	if s.From != "" {
		return validPath(s.From)
	}
	return nil
}

func validateStepPath(s *Step, path, prefix string, stateDirs []string) error {
	if path == "" {
		return nil
	}
	if err := validPath(path); err != nil {
		return err
	}
	if reservedSibling(path, s.Path, prefix) {
		return nil
	}
	if path == s.Backup && (aside(s) || recoveryBackup(s, stateDirs)) {
		return nil
	}
	return invalid("pending path must be a reserved sibling")
}

// aside permits only an explicit backup into the adoption directory.
func aside(s *Step) bool {
	return s.Action == "backup" && slices.Contains(strings.Split(filepath.ToSlash(filepath.Dir(s.Backup)), "/"), AsideDirectory)
}

// recoveryBackup permits only an owned output replacement backup stored
// directly under a recovery directory with base name matching s.ID (matching
// the current state dir or a moved state dir via the timestamped step-ID shape).
func recoveryBackup(s *Step, stateDirs []string) bool {
	if s.Action != "output" || s.Previous == nil {
		return false
	}
	base := filepath.Base(s.Backup)
	if base == "" || base != s.ID || strings.HasPrefix(base, ".") {
		return false
	}
	if IsRecoveryBackup(s.Backup) {
		return true
	}
	dir := filepath.Dir(s.Backup)
	for _, stateDir := range stateDirs {
		if stateDir != "" && dir == filepath.Join(stateDir, RecoveryDirectory) {
			return true
		}
	}
	return false
}

func reservedSibling(path, destination, prefix string) bool {
	return filepath.Dir(path) == filepath.Dir(destination) && strings.HasPrefix(path, prefix) && len(path) > len(prefix)
}

func validateEntry(e Entry) error {
	if !validEntry(e) {
		return invalid("pending entry metadata")
	}
	return nil
}

func validEntry(e Entry) bool {
	switch e.Kind {
	case "":
		return e.Hash == "" && e.Link == ""
	case "file", "directory":
		return validHash(e.Hash) && e.Link == ""
	case "link":
		return e.Link != "" && !strings.ContainsRune(e.Link, 0) && e.Hash == ""
	default:
		return false
	}
}
