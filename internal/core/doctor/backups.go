package doctor

import (
	"context"
	"errors"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"github.com/TomaszJanusz/kitbag/internal/config"
	"github.com/TomaszJanusz/kitbag/pkg/manifest"
)

const (
	rootBackupsID  = "root-backups"
	rootBackupsFix = "inspect and remove stale .before-kitbag.* entries from managed skill, command and agent roots manually; kitbag never deletes them automatically"
	backupInfix    = ".before-kitbag."
)

// backupChecks reports *.before-kitbag.* leftovers inside managed skill,
// command and agent roots of declared instances, where agents may load them.
// It is strictly read-only and never deletes anything.
func (s Service) backupChecks(context.Context) []Check {
	m, err := s.intent()
	if err != nil {
		return nil
	}
	roots, err := s.managedCollectionRoots(m)
	if err != nil {
		return nil
	}
	found, readErr := s.scanBackupRoots(roots)
	if len(found) == 0 && readErr == nil {
		return []Check{{ID: rootBackupsID, Status: OK, Message: "no .before-kitbag.* entries in managed skill, command or agent roots"}}
	}
	var parts []string
	if len(found) > 0 {
		parts = append(parts, strings.Join(found, ", "))
	}
	if readErr != nil {
		parts = append(parts, readErr.Error())
	}
	return []Check{{
		ID:      rootBackupsID,
		Status:  Warn,
		Message: "found .before-kitbag.* entries in managed roots (agents may load them): " + strings.Join(parts, "; "),
		Fix:     rootBackupsFix,
	}}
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

func (s Service) managedCollectionRoots(m *manifest.Manifest) ([]string, error) {
	home, err := s.Host.HomeDir()
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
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
	for _, primitive := range []string{"skills", "commands", "agents"} {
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
	case "skills":
		return m.Skills != nil
	case "commands":
		return m.Commands != nil
	case "agents":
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
	case "skills":
		return filepath.Join(home, ".agents", "skills")
	case "commands":
		return filepath.Join(dir, "prompts")
	default:
		return ""
	}
}

func geminiCollectionRoot(home, dir, primitive string) string {
	switch primitive {
	case "skills":
		return filepath.Join(home, ".agents", "skills")
	case "commands":
		return filepath.Join(dir, "commands")
	default:
		return ""
	}
}
