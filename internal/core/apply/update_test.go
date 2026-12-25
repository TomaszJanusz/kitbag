package apply_test

import (
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"

	"github.com/TomaszJanusz/kitbag/internal/core/apply"
	"github.com/TomaszJanusz/kitbag/internal/core/plan"
	"github.com/TomaszJanusz/kitbag/internal/core/state"
	"github.com/TomaszJanusz/kitbag/internal/platform"
	"github.com/TomaszJanusz/kitbag/internal/platform/fake"
	"github.com/TomaszJanusz/kitbag/internal/target"
)

func TestUpdateLeavesNoSiblingBackups(t *testing.T) {
	t.Parallel()
	h, store := testHost(t)
	copySkill := declaration("a")
	copySkill.Mode = "copy"
	linkSkill := declaration("b")
	linkSkill.Mode = "link"
	inst := declaration("AGENTS.md")
	inst.Kind, inst.SourcePath, inst.Content = target.Generated, "", []byte("rules v1\n")
	settings := declaration("settings.json")
	settings.Kind, settings.SourcePath, settings.Content, settings.Merger = target.Merged, "", []byte("hook v1\n"), staticMerger{}

	write(t, h, filepath.Join(copySkill.SourcePath, "SKILL.md"), "name: a\nv1\n")
	write(t, h, filepath.Join(linkSkill.SourcePath, "SKILL.md"), "name: b\nv1\n")
	// Pre-existing user file: first adoption must still keep one sibling backup.
	adopted := declaration("CLAUDE.md")
	adopted.Kind, adopted.SourcePath, adopted.Content = target.Generated, "", []byte("claude v1\n")
	write(t, h, adopted.Path, "user original\n")

	assertCode(t, run(t, h, store, request(copySkill, linkSkill, inst, settings, adopted), options("link")), apply.OK)

	// Update every managed target twice; no sibling backups may appear for updates.
	for _, ver := range []string{"v2", "v3"} {
		write(t, h, filepath.Join(copySkill.SourcePath, "SKILL.md"), "name: a\n"+ver+"\n")
		write(t, h, filepath.Join(linkSkill.SourcePath, "SKILL.md"), "name: b\n"+ver+"\n")
		inst.Content = []byte("rules " + ver + "\n")
		settings.Content = []byte("hook " + ver + "\n")
		adopted.Content = []byte("claude " + ver + "\n")
		assertCode(t, run(t, h, store, request(copySkill, linkSkill, inst, settings, adopted), options("link")), apply.OK)
	}

	content(t, h, filepath.Join(copySkill.Path, "SKILL.md"), "name: a\nv3\n")
	content(t, h, inst.Path, "rules v3\n")
	content(t, h, adopted.Path, "claude v3\n")

	// Only the one-time first-adoption backup of CLAUDE.md may exist as a sibling.
	gotSiblings := siblings(t, h, "/home/instance")
	if len(gotSiblings) != 1 || !strings.HasPrefix(gotSiblings[0], "CLAUDE.md.before-kitbag.") {
		t.Fatalf("unexpected siblings in agent root = %v; want only CLAUDE.md first-adoption backup", gotSiblings)
	}
	content(t, h, filepath.Join("/home/instance", gotSiblings[0]), "user original\n")

	// Previous owned versions must be recorded outside the agent root under state.
	dirs, err := h.Dirs()
	must(t, err)
	db := database(t, store)
	prefix := filepath.Join(dirs.State, state.RecoveryDirectory) + string(filepath.Separator)
	for _, path := range []string{copySkill.Path, inst.Path, settings.Path, adopted.Path} {
		prev := lastJournaled(t, db, path)
		if prev == nil || prev.Managed == nil || !strings.HasPrefix(prev.BackupPath, prefix) {
			t.Fatalf("%s journal = %+v; want recovery backup under %s", path, prev, prefix)
		}
	}
}

// crossDeviceFS simulates a mount boundary between stateDir and agent roots.
type crossDeviceFS struct {
	platform.FS
	stateDir string
}

func (c crossDeviceFS) Rename(oldpath, newpath string) error {
	oldInState := strings.HasPrefix(oldpath, c.stateDir+string(filepath.Separator))
	newInState := strings.HasPrefix(newpath, c.stateDir+string(filepath.Separator))
	if oldInState != newInState {
		return platform.ErrCrossDevice
	}
	return c.FS.Rename(oldpath, newpath)
}

func TestCrossDeviceRecoveryBackupAndRestore(t *testing.T) {
	t.Parallel()
	h := fake.New(fake.WithEnv(map[string]string{"HOME": "/home"}))
	dirs, err := h.Dirs()
	must(t, err)
	fsys := crossDeviceFS{FS: h, stateDir: dirs.State}
	store, err := state.New(fsys, h, state.Options{HistoryLimit: 100})
	must(t, err)

	skill := declaration("a")
	skill.Mode = "copy"
	inst := declaration("AGENTS.md")
	inst.Kind, inst.SourcePath, inst.Content = target.Generated, "", []byte("v1\n")
	write(t, h, filepath.Join(skill.SourcePath, "SKILL.md"), "skill v1\n")

	assertCode(t, run(t, fsys, store, request(skill, inst), options("copy")), apply.OK)
	const customPerm fs.FileMode = 0o644
	must(t, h.Chmod(inst.Path, customPerm))

	// Update across the simulated filesystem boundary.
	write(t, h, filepath.Join(skill.SourcePath, "SKILL.md"), "skill v2\n")
	inst.Content = []byte("v2\n")
	assertCode(t, run(t, fsys, store, request(skill, inst), options("copy")), apply.OK)

	content(t, h, filepath.Join(skill.Path, "SKILL.md"), "skill v2\n")
	content(t, h, inst.Path, "v2\n")
	assertPerm(t, h, inst.Path, customPerm)
	if got := siblings(t, h, "/home/instance"); len(got) != 0 {
		t.Fatalf("unexpected siblings after cross-device update: %v", got)
	}

	// Restore both entries across the simulated filesystem boundary via plan.Restore.
	db := database(t, store)
	restoreCrossDevice(t, fsys, store, db, skill.Path)
	restoreCrossDevice(t, fsys, store, db, inst.Path)

	content(t, h, filepath.Join(skill.Path, "SKILL.md"), "skill v1\n")
	content(t, h, inst.Path, "v1\n")
	assertPerm(t, h, inst.Path, customPerm)
	if got := siblings(t, h, "/home/instance"); len(got) != 0 {
		t.Fatalf("unexpected siblings after cross-device restore: %v", got)
	}
	if got := siblings(t, h, filepath.Join(dirs.State, state.RecoveryDirectory)); len(got) != 0 {
		t.Fatalf("unexpected staging leftovers in recovery dir: %v", got)
	}
}

func restoreCrossDevice(t *testing.T, fsys platform.FS, store *state.Store, db state.Database, path string) {
	t.Helper()
	prev := lastJournaled(t, db, path)
	if prev == nil || prev.BackupPath == "" {
		t.Fatalf("missing recovery backup for %s", path)
	}
	expected, err := plan.Inspect(fsys, path)
	must(t, err)
	backupEntry, err := plan.Inspect(fsys, prev.BackupPath)
	must(t, err)
	p := plan.Plan{
		PlanSchema: plan.SchemaVersion,
		Operations: []plan.Operation{{
			Kind:           plan.Restore,
			Path:           path,
			Classification: plan.UpdateNeeded,
			Expected:       &expected,
			Restore:        &plan.Restoration{Backup: prev.BackupPath, Entry: backupEntry, Owner: prev.Managed},
		}},
		Observations: []plan.Observation{{Path: path, Classification: plan.UpdateNeeded}},
	}
	must(t, store.WithLock(func(s *state.Session) error {
		res, execErr := apply.Execute(fsys, s, p, options("copy"))
		if execErr != nil {
			return execErr
		}
		assertCode(t, res, apply.OK)
		return nil
	}))
}

func TestCrossDeviceInterruptionConverges(t *testing.T) {
	t.Parallel()
	const maxMutations = 40
	for n := 1; n < maxMutations; n++ {
		h := fake.New(fake.WithEnv(map[string]string{"HOME": "/home"}))
		dirs, err := h.Dirs()
		must(t, err)
		xfs := crossDeviceFS{FS: h, stateDir: dirs.State}
		store, err := state.New(xfs, h, state.Options{HistoryLimit: 100})
		must(t, err)
		skill := declaration("a")
		skill.Mode = "copy"
		write(t, h, filepath.Join(skill.SourcePath, "SKILL.md"), "v1\n")
		assertCode(t, run(t, xfs, store, request(skill), options("copy")), apply.OK)

		write(t, h, filepath.Join(skill.SourcePath, "SKILL.md"), "v2\n")
		crashed := &crashFS{FS: xfs, remaining: n}
		crashedStore, err := state.New(crashed, h, state.Options{HistoryLimit: 100})
		must(t, err)
		if _, err = apply.Run(crashed, crashedStore, request(skill), options("copy")); err == nil {
			return
		}
		crashed.remaining = -1
		assertCode(t, run(t, crashed, crashedStore, request(skill), options("copy")), apply.OK)
		content(t, h, filepath.Join(skill.Path, "SKILL.md"), "v2\n")
		if got := siblings(t, h, "/home/instance"); len(got) != 0 {
			t.Fatalf("after interruption %d: siblings = %v", n, got)
		}
	}
	t.Fatal("did not reach clean completion boundary")
}

func TestRecoveryBackupsPrunedOnHistoryRotation(t *testing.T) {
	t.Parallel()
	const historyLimit = 2
	h := fake.New(fake.WithEnv(map[string]string{"HOME": "/home"}))
	store, err := state.New(h, h, state.Options{HistoryLimit: historyLimit})
	must(t, err)

	d := declaration("AGENTS.md")
	d.Kind, d.SourcePath = target.Generated, ""
	const totalVersions = 5
	for i := 1; i <= totalVersions; i++ {
		d.Content = []byte(fmt.Sprintf("rules v%d\n", i))
		assertCode(t, run(t, h, store, request(d), options("link")), apply.OK)
	}

	dirs, err := h.Dirs()
	must(t, err)
	entries, err := h.ReadDir(filepath.Join(dirs.State, state.RecoveryDirectory))
	must(t, err)
	// History retains the last 2 plans, so exactly 2 recovery backups remain.
	if len(entries) != historyLimit {
		t.Fatalf("recovery entries = %d; want %d", len(entries), historyLimit)
	}
	db := database(t, store)
	for _, entry := range db.History {
		for _, change := range entry.Changes {
			if change.Previous != nil && change.Previous.BackupPath != "" {
				if _, statErr := h.Lstat(change.Previous.BackupPath); statErr != nil {
					t.Fatalf("retained backup %s missing: %v", change.Previous.BackupPath, statErr)
				}
			}
		}
	}
}
