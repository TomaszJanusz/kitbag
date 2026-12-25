package doctor

import (
	"context"
	"errors"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"github.com/TomaszJanusz/kitbag/internal/config"
	"github.com/TomaszJanusz/kitbag/internal/core/state"
	"github.com/TomaszJanusz/kitbag/pkg/manifest"
)

const (
	rootBackupsID         = "root-backups"
	rootBackupsFix        = "inspect and remove unreferenced .before-kitbag.* leftovers from managed skill, command and agent roots manually; kitbag never deletes backups automatically"
	rootBackupsNoStateFix = "inspect .before-kitbag.* entries manually after repairing state; do not delete backups still needed for unmanage or revert"
	rootBackupsPermFix    = "check directory permissions on managed skill, command and agent roots"
	rootBackupsResolveFix = "use absolute CODEX_HOME/CLAUDE_CONFIG_DIR or explicit instance dirs"
	backupInfix           = ".before-kitbag."
	collectionRootSkill   = "skills"
	collectionRootCommand = "commands"
	collectionRootAgent   = "agents"
)

// backupChecks reports unreferenced *.before-kitbag.* leftovers inside managed
// skill, command and agent roots of declared instances, where agents may load
// them. Backups still referenced by state.json (for unmanage or revert) are
// distinguished and never recommended for deletion. It is strictly read-only.
func (s Service) backupChecks(context.Context) []Check {
	m, err := s.intent()
	if err != nil {
		// Unavailable manifest prerequisite is already reported by manifestChecks.
		return nil
	}
	referenced, stateRoots, stateOK := s.backupState()
	roots, err := s.managedCollectionRoots(m, stateRoots)
	if err != nil {
		return []Check{result(rootBackupsID, "cannot resolve managed roots", rootBackupsResolveFix, err, Warn)}
	}
	found, readErr := s.scanBackupRoots(roots)
	return []Check{formatBackupCheck(found, readErr, referenced, stateOK)}
}

func formatBackupCheck(found []string, readErr error, referenced map[string]bool, stateOK bool) Check {
	if len(found) == 0 {
		if readErr == nil {
			return Check{ID: rootBackupsID, Status: OK, Message: "no .before-kitbag.* entries in managed skill, command or agent roots"}
		}
		return Check{ID: rootBackupsID, Status: Warn, Message: "cannot inspect managed roots for .before-kitbag.* entries: " + readErr.Error(), Fix: rootBackupsPermFix}
	}
	if !stateOK {
		return unverifiedBackupCheck(found, readErr)
	}
	unreferenced, retained := partitionBackups(found, referenced)
	if len(unreferenced) == 0 {
		return retainedOnlyCheck(retained, readErr)
	}
	return unreferencedBackupCheck(unreferenced, retained, readErr)
}

func unverifiedBackupCheck(found []string, readErr error) Check {
	msg := "found .before-kitbag.* entries in managed roots (state unavailable; could not verify which backups are still referenced): " + strings.Join(found, ", ")
	fix := rootBackupsNoStateFix
	if readErr != nil {
		msg += "; " + readErr.Error()
		fix += "; " + rootBackupsPermFix
	}
	return Check{ID: rootBackupsID, Status: Warn, Message: msg, Fix: fix}
}

func retainedOnlyCheck(retained []string, readErr error) Check {
	note := "retained state-referenced backups for unmanage/revert: " + strings.Join(retained, ", ")
	if readErr != nil {
		return Check{
			ID:      rootBackupsID,
			Status:  Warn,
			Message: "cannot inspect managed roots for .before-kitbag.* entries: " + readErr.Error() + " (" + note + ")",
			Fix:     rootBackupsPermFix,
		}
	}
	return Check{
		ID:      rootBackupsID,
		Status:  OK,
		Message: "no unreferenced .before-kitbag.* leftovers in managed roots (" + note + ")",
	}
}

func unreferencedBackupCheck(unreferenced, retained []string, readErr error) Check {
	msg := "found unreferenced .before-kitbag.* leftovers in managed roots (agents may load them): " + strings.Join(unreferenced, ", ")
	if len(retained) > 0 {
		msg += "; state-referenced backups kept for unmanage/revert (do not delete): " + strings.Join(retained, ", ")
	}
	fix := rootBackupsFix
	if readErr != nil {
		msg += "; " + readErr.Error()
		fix += "; " + rootBackupsPermFix
	}
	return Check{ID: rootBackupsID, Status: Warn, Message: msg, Fix: fix}
}

func partitionBackups(found []string, referenced map[string]bool) (unreferenced, retained []string) {
	for _, path := range found {
		if referenced[path] {
			retained = append(retained, path)
		} else {
			unreferenced = append(unreferenced, path)
		}
	}
	return unreferenced, retained
}

// backupState loads state.json read-only to collect backup paths still needed
// for unmanage/revert and parent directories of managed collection targets.
func (s Service) backupState() (referenced map[string]bool, roots []string, ok bool) {
	referenced = map[string]bool{}
	if s.Store == nil {
		return referenced, nil, false
	}
	seenRoots := map[string]bool{}
	err := s.Store.WithLock(func(session *state.Session) error {
		db, loadErr := session.Load()
		if loadErr != nil {
			return loadErr
		}
		collectStateBackups(db, referenced)
		collectStateCollectionRoots(db.Targets, seenRoots)
		return nil
	})
	if err != nil {
		return map[string]bool{}, nil, false
	}
	return referenced, slices.Sorted(maps.Keys(seenRoots)), true
}

func collectStateBackups(db state.Database, out map[string]bool) {
	for _, entry := range db.History {
		addReferencedBackups(entry.Changes, out)
	}
	addReferencedBackups(db.Backups, out)
	if db.Pending != nil {
		if db.Pending.Backup != "" {
			out[db.Pending.Backup] = true
		}
		if db.Pending.From != "" {
			out[db.Pending.From] = true
		}
	}
}

func addReferencedBackups(changes []state.Change, out map[string]bool) {
	for _, change := range changes {
		if change.Previous != nil && change.Previous.BackupPath != "" {
			out[change.Previous.BackupPath] = true
		}
	}
}

func collectStateCollectionRoots(targets []state.Target, seen map[string]bool) {
	for _, t := range targets {
		for _, owner := range t.Owners {
			if isCollectionPrimitive(owner.Primitive) {
				seen[filepath.Dir(t.Path)] = true
			}
		}
	}
}

func isCollectionPrimitive(primitive string) bool {
	return primitive == collectionRootSkill || primitive == collectionRootCommand || primitive == collectionRootAgent
}

func (s Service) scanBackupRoots(roots []string) ([]string, error) {
	var found []string
	var err error
	for _, root := range roots {
		entries, readErr := s.Host.ReadDir(root)
		err = errors.Join(err, optionalError(readErr))
		for _, entry := range entries {
			if isBeforeKitbagEntry(entry.Name()) {
				found = append(found, filepath.Join(root, entry.Name()))
			}
		}
	}
	slices.Sort(found)
	return found, err
}

func isBeforeKitbagEntry(name string) bool {
	lower := strings.ToLower(name)
	idx := strings.Index(lower, backupInfix)
	return idx > 0 && idx+len(backupInfix) < len(lower)
}

func (s Service) managedCollectionRoots(m *manifest.Manifest, stateRoots []string) ([]string, error) {
	home, err := s.Host.HomeDir()
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for _, root := range stateRoots {
		seen[root] = true
	}
	for _, name := range slices.Sorted(maps.Keys(m.Targets)) {
		t := m.Targets[name]
		if t.Enabled != nil && !*t.Enabled {
			continue
		}
		if err = s.addTargetCollectionRoots(home, m, t, seen); err != nil {
			return nil, err
		}
	}
	return slices.Sorted(maps.Keys(seen)), nil
}

func (s Service) addTargetCollectionRoots(home string, m *manifest.Manifest, t manifest.Target, seen map[string]bool) error {
	if len(t.Instances) == 0 {
		dir, err := s.Homes.Home(s.Host, t.Agent)
		if err != nil {
			return err
		}
		if dir != "" {
			addInstanceCollectionRoots(home, m, t, manifest.Instance{}, dir, seen)
		}
		return nil
	}
	for _, key := range slices.Sorted(maps.Keys(t.Instances)) {
		in := t.Instances[key]
		if in.Enabled == nil || *in.Enabled {
			addInstanceCollectionRoots(home, m, t, in, config.Expand(home, in.Dir), seen)
		}
	}
	return nil
}

func addInstanceCollectionRoots(home string, m *manifest.Manifest, t manifest.Target, in manifest.Instance, dir string, seen map[string]bool) {
	for _, primitive := range []string{collectionRootSkill, collectionRootCommand, collectionRootAgent} {
		if !primitiveDeclared(m, primitive) || !primitiveEnabled(t, in, primitive) {
			continue
		}
		if root := collectionRoot(home, t.Agent, dir, in.Roots, primitive); root != "" {
			seen[root] = true
		}
	}
}

func primitiveDeclared(m *manifest.Manifest, primitive string) bool {
	switch primitive {
	case collectionRootSkill:
		return m.Skills != nil
	case collectionRootCommand:
		return m.Commands != nil
	case collectionRootAgent:
		return m.Agents != nil
	default:
		return false
	}
}

func primitiveEnabled(t manifest.Target, in manifest.Instance, primitive string) bool {
	if e := in.Primitives[primitive].Enabled; e != nil {
		return *e
	}
	if e := t.Primitives[primitive].Enabled; e != nil {
		return *e
	}
	return true
}

func collectionRoot(home, agent, dir string, roots map[string]string, primitive string) string {
	if r := roots[primitive]; r != "" {
		return config.Expand(home, r)
	}
	return defaultCollectionRoot(home, agent, dir, primitive)
}

func defaultCollectionRoot(home, agent, dir, primitive string) string {
	switch agent {
	case "claude", "opencode":
		return filepath.Join(dir, primitive)
	case "codex":
		return codexCollectionRoot(home, dir, primitive)
	case "gemini":
		return geminiCollectionRoot(home, dir, primitive)
	default:
		return ""
	}
}

func codexCollectionRoot(home, dir, primitive string) string {
	switch primitive {
	case collectionRootSkill:
		return filepath.Join(home, ".agents", "skills")
	case collectionRootCommand:
		return filepath.Join(dir, "prompts")
	default:
		return ""
	}
}

func geminiCollectionRoot(home, dir, primitive string) string {
	switch primitive {
	case collectionRootSkill:
		return filepath.Join(home, ".agents", "skills")
	case collectionRootCommand:
		return filepath.Join(dir, "commands")
	default:
		return ""
	}
}
