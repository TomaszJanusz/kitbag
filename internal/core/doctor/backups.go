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
	"github.com/TomaszJanusz/kitbag/internal/platform"
	"github.com/TomaszJanusz/kitbag/pkg/manifest"
)

const (
	rootBackupsID         = "root-backups"
	rootBackupsFix        = "inspect unreferenced .before-kitbag.* leftovers in managed skill, command and agent roots manually (they may be your own files if state was lost) and remove stale ones; kitbag never deletes backups automatically"
	rootBackupsManagedFix = "inspect and remove these .before-kitbag.* entries manually (agents may load them; they may contain local edits; removing them only drops kitbag revert for that plan)"
	rootBackupsLockedFix  = "wait for the running sync or daemon to exit and retry; do not delete backups still needed for unmanage or revert"
	rootBackupsNoStateFix = "inspect .before-kitbag.* entries manually after repairing state; do not delete backups still needed for unmanage or revert"
	rootBackupsPermFix    = "check directory permissions on managed skill, command and agent roots"
	rootBackupsResolveFix = "use absolute CODEX_HOME/CLAUDE_CONFIG_DIR or explicit instance dirs"
	backupInfix           = ".before-kitbag."
	collectionRootSkill   = "skills"
	collectionRootCommand = "commands"
	collectionRootAgent   = "agents"
)

type backupStateInfo struct {
	err            error
	userOriginals  map[string]bool
	managedBackups map[string]bool
	roots          []string
	loaded         bool
}

// backupChecks reports loadable *.before-kitbag.* entries inside managed skill,
// command and agent roots of declared instances. User originals recorded with
// Managed == nil (first adoption) stay OK and are never recommended for
// deletion; previous KitBag outputs (Managed != nil, e.g. from 0.1.4 updates or
// revert --force) and unreferenced leftovers emit WARN. Strictly read-only.
func (s Service) backupChecks(context.Context) []Check {
	m, err := s.intent()
	if err != nil {
		// Unavailable manifest prerequisite is already reported by manifestChecks.
		return nil
	}
	info := s.backupState()
	roots, err := s.managedCollectionRoots(m, info.roots)
	if err != nil {
		return []Check{result(rootBackupsID, "cannot resolve managed roots", rootBackupsResolveFix, err, Warn)}
	}
	found, readErr := s.scanBackupRoots(roots)
	return []Check{formatBackupCheck(found, readErr, info)}
}

func formatBackupCheck(found []string, readErr error, info backupStateInfo) Check {
	if len(found) == 0 {
		if readErr == nil {
			return Check{ID: rootBackupsID, Status: OK, Message: "no .before-kitbag.* entries in managed skill, command or agent roots"}
		}
		return Check{ID: rootBackupsID, Status: Warn, Message: "cannot inspect managed roots for .before-kitbag.* entries: " + readErr.Error(), Fix: rootBackupsPermFix}
	}
	if !info.loaded {
		return unverifiedBackupCheck(found, readErr, info.err)
	}
	unreferenced, managed, originals := partitionBackups(found, info)
	if len(unreferenced) == 0 && len(managed) == 0 {
		return originalsOnlyCheck(originals, readErr)
	}
	return flaggedBackupsCheck(unreferenced, managed, originals, readErr)
}

func unverifiedBackupCheck(found []string, readErr, stateErr error) Check {
	reason, fix := "state unavailable", rootBackupsNoStateFix
	if errors.Is(stateErr, platform.ErrLocked) {
		reason, fix = "state lock busy", rootBackupsLockedFix
	}
	msg := "found .before-kitbag.* entries in managed roots (" + reason + "; could not verify which backups are user originals): " + strings.Join(found, ", ")
	if readErr != nil {
		msg += "; " + readErr.Error()
		fix += "; " + rootBackupsPermFix
	}
	return Check{ID: rootBackupsID, Status: Warn, Message: msg, Fix: fix}
}

func originalsOnlyCheck(originals []string, readErr error) Check {
	note := "retained user original backups for unmanage/revert: " + strings.Join(originals, ", ")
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
		Message: "no stale .before-kitbag.* leftovers in managed roots (" + note + ")",
	}
}

func flaggedBackupsCheck(unreferenced, managed, originals []string, readErr error) Check {
	var parts, fixes []string
	if len(unreferenced) > 0 {
		parts = append(parts, "unreferenced .before-kitbag.* leftovers in managed roots (agents may load them): "+strings.Join(unreferenced, ", "))
		fixes = append(fixes, rootBackupsFix)
	}
	if len(managed) > 0 {
		parts = append(parts, "history-referenced KitBag .before-kitbag.* backups in managed roots (agents may load them): "+strings.Join(managed, ", "))
		fixes = append(fixes, rootBackupsManagedFix)
	}
	if len(originals) > 0 {
		parts = append(parts, "user original backups kept for unmanage/revert (do not delete): "+strings.Join(originals, ", "))
	}
	if readErr != nil {
		parts = append(parts, readErr.Error())
		fixes = append(fixes, rootBackupsPermFix)
	}
	return Check{ID: rootBackupsID, Status: Warn, Message: "found " + strings.Join(parts, "; "), Fix: strings.Join(fixes, "; ")}
}

func partitionBackups(found []string, info backupStateInfo) (unreferenced, managed, originals []string) {
	for _, path := range found {
		switch {
		case info.userOriginals[path]:
			originals = append(originals, path)
		case info.managedBackups[path]:
			managed = append(managed, path)
		default:
			unreferenced = append(unreferenced, path)
		}
	}
	return unreferenced, managed, originals
}

// backupState loads state.json read-only to classify referenced backups (user
// originals vs previous KitBag outputs) and collect parent directories of
// managed collection targets.
func (s Service) backupState() backupStateInfo {
	info := backupStateInfo{
		userOriginals:  map[string]bool{},
		managedBackups: map[string]bool{},
	}
	if s.Store == nil {
		return info
	}
	seenRoots := map[string]bool{}
	err := s.Store.WithLock(func(session *state.Session) error {
		db, loadErr := session.Load()
		if loadErr != nil {
			return loadErr
		}
		collectStateBackups(db, &info)
		collectStateCollectionRoots(db.Targets, seenRoots)
		return nil
	})
	if err != nil {
		info.err = err
		return info
	}
	info.roots = slices.Sorted(maps.Keys(seenRoots))
	info.loaded = true
	return info
}

func collectStateBackups(db state.Database, info *backupStateInfo) {
	for _, entry := range db.History {
		classifyHistoryBackups(entry.Changes, info)
	}
	for _, change := range db.Backups {
		if change.Previous != nil && change.Previous.BackupPath != "" {
			info.userOriginals[change.Previous.BackupPath] = true
		}
	}
	if db.Pending != nil {
		if db.Pending.Backup != "" {
			info.userOriginals[db.Pending.Backup] = true
		}
		if db.Pending.From != "" {
			info.userOriginals[db.Pending.From] = true
		}
	}
}

func classifyHistoryBackups(changes []state.Change, info *backupStateInfo) {
	for _, change := range changes {
		prev := change.Previous
		if prev == nil || prev.BackupPath == "" {
			continue
		}
		if prev.Managed == nil {
			info.userOriginals[prev.BackupPath] = true
		} else {
			info.managedBackups[prev.BackupPath] = true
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
