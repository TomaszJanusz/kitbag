package apply_test

import (
	"errors"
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
	copySkill, linkSkill, inst, settings, adopted := setupUpdateTargets(t, h)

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
	assertUpdateBackupsInState(t, h, store, []string{copySkill.Path, inst.Path, settings.Path, adopted.Path})
}

func setupUpdateTargets(t *testing.T, h *fake.Host) (copySkill, linkSkill, inst, settings, adopted target.Target) {
	t.Helper()
	copySkill = declaration("a")
	copySkill.Mode = "copy"
	linkSkill = declaration("b")
	linkSkill.Mode = "link"
	inst = declaration("AGENTS.md")
	inst.Path = "/home/codex/AGENTS.md"
	inst.Kind, inst.SourcePath, inst.Content = target.Generated, "", []byte("rules v1\n")
	settings = declaration("settings.json")
	settings.Kind, settings.SourcePath, settings.Content, settings.Merger = target.Merged, "", []byte("hook v1\n"), staticMerger{}
	adopted = declaration("CLAUDE.md")
	adopted.Kind, adopted.SourcePath, adopted.Content = target.Generated, "", []byte("claude v1\n")

	write(t, h, filepath.Join(copySkill.SourcePath, "SKILL.md"), "name: a\nv1\n")
	write(t, h, filepath.Join(linkSkill.SourcePath, "SKILL.md"), "name: b\nv1\n")
	// Pre-existing user file: first adoption must still keep one sibling backup.
	write(t, h, adopted.Path, "user original\n")
	return copySkill, linkSkill, inst, settings, adopted
}

func assertUpdateBackupsInState(t *testing.T, h *fake.Host, store *state.Store, paths []string) {
	t.Helper()
	// Only the one-time first-adoption backup of CLAUDE.md may exist as a sibling.
	gotSiblings := siblings(t, h, "/home/instance")
	if len(gotSiblings) != 1 || !strings.HasPrefix(gotSiblings[0], "CLAUDE.md.before-kitbag.") {
		t.Fatalf("unexpected siblings in /home/instance = %v; want only CLAUDE.md first-adoption backup", gotSiblings)
	}
	if codexSiblings := siblings(t, h, "/home/codex"); len(codexSiblings) != 0 {
		t.Fatalf("unexpected siblings in /home/codex = %v", codexSiblings)
	}
	content(t, h, filepath.Join("/home/instance", gotSiblings[0]), "user original\n")

	// Previous owned versions must be recorded outside agent roots under state.
	dirs, err := h.Dirs()
	must(t, err)
	db := database(t, store)
	prefix := filepath.Join(dirs.State, state.RecoveryDirectory) + string(filepath.Separator)
	for _, path := range paths {
		prev := lastJournaled(t, db, path)
		if prev == nil || prev.Managed == nil || !strings.HasPrefix(prev.BackupPath, prefix) {
			t.Fatalf("%s journal = %+v; want recovery backup under %s", path, prev, prefix)
		}
	}
	assertRecoveryStoreConsistent(t, h, dirs.State, db)
}

// crossDeviceFS simulates a mount boundary between outsideDir and everything else.
type crossDeviceFS struct {
	platform.FS
	outsideDir string
}

func (c crossDeviceFS) Rename(oldpath, newpath string) error {
	oldOutside := strings.HasPrefix(oldpath, c.outsideDir+string(filepath.Separator))
	newOutside := strings.HasPrefix(newpath, c.outsideDir+string(filepath.Separator))
	if oldOutside != newOutside {
		return platform.ErrCrossDevice
	}
	return c.FS.Rename(oldpath, newpath)
}

func assertRecoveryStoreConsistent(t *testing.T, fsys platform.FS, stateDir string, db state.Database) {
	t.Helper()
	dir := filepath.Join(stateDir, state.RecoveryDirectory)
	referenced := referencedRecoveryHashes(db, dir)
	entries, err := fsys.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		if len(referenced) != 0 {
			t.Fatalf("recovery dir %s missing for %d referenced backups", dir, len(referenced))
		}
		return
	}
	must(t, err)
	for _, entry := range entries {
		verifyRecoveryEntry(t, fsys, filepath.Join(dir, entry.Name()), referenced)
	}
	if len(entries) != len(referenced) {
		t.Fatalf("recovery dir entries = %d; want %d", len(entries), len(referenced))
	}
}

func referencedRecoveryHashes(db state.Database, dir string) map[string]string {
	prefix := dir + string(filepath.Separator)
	referenced := map[string]string{}
	for _, entry := range db.History {
		for _, change := range entry.Changes {
			prev := change.Previous
			if prev != nil && strings.HasPrefix(prev.BackupPath, prefix) {
				referenced[prev.BackupPath] = prev.WrittenHash
			}
		}
	}
	return referenced
}

func verifyRecoveryEntry(t *testing.T, fsys platform.FS, full string, referenced map[string]string) {
	t.Helper()
	if strings.Contains(filepath.Base(full), ".kitbag-stage") {
		t.Fatalf("staging leftover in recovery dir: %s", full)
	}
	wantHash, ok := referenced[full]
	if !ok {
		t.Fatalf("unreferenced entry in recovery dir: %s", full)
	}
	got, err := plan.Inspect(fsys, full)
	must(t, err)
	if got.Hash != wantHash {
		t.Fatalf("recovery entry %s hash = %s; want %s", full, got.Hash, wantHash)
	}
}

func TestCrossDeviceRecoveryBackupAndRestore(t *testing.T) {
	t.Parallel()
	h := fake.New(fake.WithEnv(map[string]string{"HOME": "/home"}))
	dirs, err := h.Dirs()
	must(t, err)
	fsys := crossDeviceFS{FS: h, outsideDir: dirs.State}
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
	assertRecoveryStoreConsistent(t, h, dirs.State, database(t, store))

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
	entries, err := h.ReadDir(filepath.Join(dirs.State, state.RecoveryDirectory))
	must(t, err)
	if len(entries) != 0 {
		t.Fatalf("recovery dir not empty after restoring all backups: %v", entries)
	}
}

func buildRestorePlan(t *testing.T, fsys platform.FS, db state.Database, path string) plan.Plan {
	t.Helper()
	prev := lastJournaled(t, db, path)
	if prev == nil || prev.BackupPath == "" {
		t.Fatalf("missing recovery backup for %s", path)
	}
	expected, err := plan.Inspect(fsys, path)
	must(t, err)
	backupEntry, err := plan.Inspect(fsys, prev.BackupPath)
	must(t, err)
	return plan.Plan{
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
}

func restoreCrossDevice(t *testing.T, fsys platform.FS, store *state.Store, db state.Database, path string) {
	t.Helper()
	p := buildRestorePlan(t, fsys, db, path)
	must(t, store.WithLock(func(s *state.Session) error {
		res, execErr := apply.Execute(fsys, s, p, options("copy"))
		if execErr != nil {
			return execErr
		}
		assertCode(t, res, apply.OK)
		return nil
	}))
}

func TestCrossDeviceDoubleInterruptionConverges(t *testing.T) {
	t.Parallel()
	const maxMutations = 40
	for n := 1; n < maxMutations; n++ {
		if !testCrossDeviceDoubleStep(t, n) {
			return
		}
	}
	t.Fatal("did not reach clean completion boundary")
}

func testCrossDeviceDoubleStep(t *testing.T, n int) bool {
	t.Helper()
	const maxRecoveryMutations = 30
	for m := range maxRecoveryMutations {
		h, xfs, dirs, skill := setupCrossDeviceSkill(t)
		write(t, h, filepath.Join(skill.SourcePath, "SKILL.md"), "v2\n")

		crashed := &crashFS{FS: xfs, remaining: n}
		crashedStore, err := state.New(crashed, h, state.Options{HistoryLimit: 100})
		must(t, err)
		if _, err = apply.Run(crashed, crashedStore, request(skill), options("copy")); err == nil {
			return false
		}
		// m == 0 runs uninterrupted recovery; m > 0 interrupts recovery at mutation m.
		if m > 0 {
			rec := &crashFS{FS: xfs, remaining: m}
			recStore, recErr := state.New(rec, h, state.Options{HistoryLimit: 100})
			must(t, recErr)
			if err = recStore.WithLock(func(s *state.Session) error { return apply.Recover(rec, s) }); err == nil {
				break
			}
		}
		finalStore, err := state.New(xfs, h, state.Options{HistoryLimit: 100})
		must(t, err)
		assertCode(t, run(t, xfs, finalStore, request(skill), options("copy")), apply.OK)
		content(t, h, filepath.Join(skill.Path, "SKILL.md"), "v2\n")
		if got := siblings(t, h, "/home/instance"); len(got) != 0 {
			t.Fatalf("after interruptions (%d,%d): siblings = %v", n, m, got)
		}
		assertRecoveryStoreConsistent(t, h, dirs.State, database(t, finalStore))
	}
	return true
}

func setupCrossDeviceSkill(t *testing.T) (*fake.Host, crossDeviceFS, platform.Dirs, target.Target) {
	t.Helper()
	h := fake.New(fake.WithEnv(map[string]string{"HOME": "/home"}))
	dirs, err := h.Dirs()
	must(t, err)
	xfs := crossDeviceFS{FS: h, outsideDir: dirs.State}
	store, err := state.New(xfs, h, state.Options{HistoryLimit: 100})
	must(t, err)
	skill := declaration("a")
	skill.Mode = "copy"
	write(t, h, filepath.Join(skill.SourcePath, "SKILL.md"), "v1\n")
	assertCode(t, run(t, xfs, store, request(skill), options("copy")), apply.OK)
	return h, xfs, dirs, skill
}

func TestCrossDeviceRevertInterruptionConverges(t *testing.T) {
	t.Parallel()
	const maxMutations = 40
	for n := 1; n < maxMutations; n++ {
		if !testCrossDeviceRevertStep(t, n) {
			return
		}
	}
	t.Fatal("did not reach clean revert boundary")
}

func testCrossDeviceRevertStep(t *testing.T, n int) bool {
	t.Helper()
	h, xfs, dirs, skill := setupCrossDeviceSkill(t)
	write(t, h, filepath.Join(skill.SourcePath, "SKILL.md"), "v2\n")
	store, err := state.New(xfs, h, state.Options{HistoryLimit: 100})
	must(t, err)
	assertCode(t, run(t, xfs, store, request(skill), options("copy")), apply.OK)

	p := buildRestorePlan(t, xfs, database(t, store), skill.Path)
	crashed := &crashFS{FS: xfs, remaining: n}
	crashedStore, err := state.New(crashed, h, state.Options{HistoryLimit: 100})
	must(t, err)
	err = crashedStore.WithLock(func(s *state.Session) error {
		_, execErr := apply.Execute(crashed, s, p, options("copy"))
		return execErr
	})
	if err == nil {
		return false
	}
	// Recover cleanly, then finish restore if rollback restored v2.
	must(t, store.WithLock(func(s *state.Session) error { return apply.Recover(xfs, s) }))
	data, readErr := h.ReadFile(filepath.Join(skill.Path, "SKILL.md"))
	must(t, readErr)
	if string(data) == "v2\n" {
		restoreCrossDevice(t, xfs, store, database(t, store), skill.Path)
	}
	content(t, h, filepath.Join(skill.Path, "SKILL.md"), "v1\n")
	if got := siblings(t, h, "/home/instance"); len(got) != 0 {
		t.Fatalf("after revert interruption %d: siblings = %v", n, got)
	}
	entries, err := h.ReadDir(filepath.Join(dirs.State, state.RecoveryDirectory))
	must(t, err)
	if len(entries) != 0 {
		t.Fatalf("after revert interruption %d: recovery dir not empty: %v", n, entries)
	}
	return true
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
	assertRecoveryStoreConsistent(t, h, dirs.State, database(t, store))
}

type failRemoveInDirFS struct {
	platform.FS
	dir string
}

func (f failRemoveInDirFS) Remove(path string) error {
	if strings.HasPrefix(path, f.dir+string(filepath.Separator)) {
		return fs.ErrPermission
	}
	return f.FS.Remove(path)
}

func TestPruneFailureWarnsWithoutFailingApply(t *testing.T) {
	t.Parallel()
	const historyLimit = 1
	h := fake.New(fake.WithEnv(map[string]string{"HOME": "/home"}))
	dirs, err := h.Dirs()
	must(t, err)
	store, err := state.New(h, h, state.Options{HistoryLimit: historyLimit})
	must(t, err)

	d := declaration("AGENTS.md")
	d.Kind, d.SourcePath, d.Content = target.Generated, "", []byte("v1\n")
	assertCode(t, run(t, h, store, request(d), options("link")), apply.OK)
	d.Content = []byte("v2\n")
	assertCode(t, run(t, h, store, request(d), options("link")), apply.OK)

	// On v3, v1 expires and pruning fails; apply must still succeed with a warning.
	d.Content = []byte("v3\n")
	failFS := failRemoveInDirFS{FS: h, dir: filepath.Join(dirs.State, state.RecoveryDirectory)}
	failStore, err := state.New(failFS, h, state.Options{HistoryLimit: historyLimit})
	must(t, err)
	res, err := apply.Run(failFS, failStore, request(d), options("link"))
	must(t, err)
	assertCode(t, res, apply.Warnings)
	content(t, h, d.Path, "v3\n")
	if len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0].Message, "prune") {
		t.Fatalf("warnings = %+v; want prune warning", res.Warnings)
	}
}

func TestStateLossSkipsInitialRecoveryPrune(t *testing.T) {
	t.Parallel()
	h, store := testHost(t)
	dirs, err := h.Dirs()
	must(t, err)
	orphan := filepath.Join(dirs.State, state.RecoveryDirectory, "20260102T030405.000000000Z-0")
	write(t, h, orphan, "previous recovery copy\n")

	// Fresh/recreated state (no state.json) must not wipe pre-existing recovery copies.
	d := declaration("AGENTS.md")
	d.Kind, d.SourcePath, d.Content = target.Generated, "", []byte("v1\n")
	assertCode(t, run(t, h, store, request(d), options("link")), apply.OK)
	content(t, h, orphan, "previous recovery copy\n")
}

func TestCrossDeviceAdoptionMoveInterruptionConverges(t *testing.T) {
	t.Parallel()
	const maxMutations = 30
	for n := 1; n < maxMutations; n++ {
		if !testCrossDeviceAdoptionDoubleStep(t, n) {
			return
		}
	}
	t.Fatal("did not reach clean adoption boundary")
}

func testCrossDeviceAdoptionDoubleStep(t *testing.T, n int) bool {
	t.Helper()
	const maxRecoveryMutations = 20
	for m := range maxRecoveryMutations {
		h, xfs, skillPath, backupPath, p := setupCrossDeviceAdoption(t)
		crashed := &crashFS{FS: xfs, remaining: n}
		crashedStore, err := state.New(crashed, h, state.Options{HistoryLimit: 100})
		must(t, err)
		err = crashedStore.WithLock(func(s *state.Session) error {
			_, execErr := apply.Execute(crashed, s, p, options("link"))
			return execErr
		})
		if err == nil {
			return false
		}
		if m > 0 {
			rec := &crashFS{FS: xfs, remaining: m}
			recStore, recErr := state.New(rec, h, state.Options{HistoryLimit: 100})
			must(t, recErr)
			if err = recStore.WithLock(func(s *state.Session) error { return apply.Recover(rec, s) }); err == nil {
				break
			}
		}
		finishAdoptionAfterRecovery(t, h, xfs, skillPath, backupPath, p)
	}
	return true
}

func setupCrossDeviceAdoption(t *testing.T) (*fake.Host, crossDeviceFS, string, string, plan.Plan) {
	t.Helper()
	h := fake.New(fake.WithEnv(map[string]string{"HOME": "/home"}))
	asideRoot := "/home/.agents/skills-before-kitbag"
	xfs := crossDeviceFS{FS: h, outsideDir: asideRoot}
	skillPath := "/home/instance/skill"
	backupPath := asideRoot + "/instance/skill"
	write(t, h, filepath.Join(skillPath, "SKILL.md"), "user skill\n")
	write(t, h, filepath.Join(skillPath, "extra.txt"), "more data\n")
	expected, err := plan.Inspect(xfs, skillPath)
	must(t, err)
	p := plan.Plan{
		PlanSchema: plan.SchemaVersion,
		Operations: []plan.Operation{{
			Kind:           plan.Backup,
			Path:           skillPath,
			BackupPath:     backupPath,
			Classification: plan.UnmanagedObstacle,
			Expected:       &expected,
		}},
		Observations: []plan.Observation{{Path: skillPath, Classification: plan.UnmanagedObstacle}},
	}
	return h, xfs, skillPath, backupPath, p
}

func finishAdoptionAfterRecovery(t *testing.T, h *fake.Host, xfs crossDeviceFS, skillPath, backupPath string, p plan.Plan) {
	t.Helper()
	store, err := state.New(xfs, h, state.Options{HistoryLimit: 100})
	must(t, err)
	must(t, store.WithLock(func(s *state.Session) error { return apply.Recover(xfs, s) }))
	if _, statErr := h.Lstat(skillPath); statErr == nil {
		must(t, store.WithLock(func(s *state.Session) error {
			res, execErr := apply.Execute(xfs, s, p, options("link"))
			if execErr != nil {
				return execErr
			}
			assertCode(t, res, apply.OK)
			return nil
		}))
	}
	content(t, h, filepath.Join(backupPath, "SKILL.md"), "user skill\n")
	content(t, h, filepath.Join(backupPath, "extra.txt"), "more data\n")
}

func TestRecoverPendingAfterStateDirMoved(t *testing.T) {
	t.Parallel()
	const dirPerm = 0o700
	h := fake.New(fake.WithEnv(map[string]string{
		"HOME":           "/home",
		"XDG_STATE_HOME": "/home/statelink",
	}))
	must(t, h.MkdirAll("/home/real1", dirPerm))
	must(t, h.Link("/home/real1", "/home/statelink"))
	store, err := state.New(h, h, state.Options{HistoryLimit: 100})
	must(t, err)

	d := declaration("AGENTS.md")
	d.Kind, d.SourcePath, d.Content = target.Generated, "", []byte("v1\n")
	assertCode(t, run(t, h, store, request(d), options("link")), apply.OK)

	// Interrupt v2 update right after moving v1 into real1/kitbag/backups/<id>.
	d.Content = []byte("v2\n")
	const stopAfterMoveAside = 5
	crashed := &crashFS{FS: h, remaining: stopAfterMoveAside}
	crashedStore, err := state.New(crashed, h, state.Options{HistoryLimit: 100})
	must(t, err)
	if _, err = apply.Run(crashed, crashedStore, request(d), options("link")); err == nil {
		t.Fatal("expected interruption before step completion")
	}

	// Move real1 -> real2 and repoint statelink while Pending points at real1.
	must(t, h.Rename("/home/real1", "/home/real2"))
	must(t, h.Link("/home/real2", "/home/statelink"))

	assertCode(t, run(t, h, store, request(d), options("link")), apply.OK)
	content(t, h, d.Path, "v2\n")
	if got := siblings(t, h, "/home/instance"); len(got) != 0 {
		t.Fatalf("unexpected siblings after state-move recovery: %v", got)
	}
}
