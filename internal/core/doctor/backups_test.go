package doctor

import (
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/TomaszJanusz/kitbag/internal/core/state"
	"github.com/TomaszJanusz/kitbag/internal/platform/fake"
)

const multiRootManifest = `schema = 1
[skills]
dirs = ["skills"]
[commands]
dir = "commands"
[agents]
dir = "agents"
[targets.claude]
agent = "claude"
[targets.codex]
agent = "codex"
[targets.opencode]
agent = "opencode"
[targets.agy]
agent = "generic"
[targets.agy.instances.main]
dir = "~/.gemini/config"
roots = { skills = "~/.gemini/config/skills" }
`

func TestRootBackupsCleanAndDetected(t *testing.T) {
	t.Parallel()
	s, host := subjectWith(t, nil, multiRootManifest)
	for _, dir := range []string{"skills", "commands", "agents"} {
		must(t, host.MkdirAll(filepath.Join(s.Repository, dir), probeDirPerm))
	}
	home := testHome()

	// Clean roots report OK; instruction backups outside collection roots are ignored.
	must(t, host.MkdirAll(filepath.Join(home, ".claude", "skills", "a"), probeDirPerm))
	must(t, host.WriteAtomic(filepath.Join(home, ".claude", "CLAUDE.md.before-kitbag.20260102T030405.000000000Z-0"), []byte("user\n"), probeFilePerm))
	assertChecks(t, Report{Checks: s.backupChecks(t.Context())}, []string{rootBackupsID}, []expect{
		{rootBackupsID, "no .before-kitbag.* entries", "", OK},
	})

	// Seed leftover .before-kitbag.* entries across skill, command and agent roots.
	leftovers := []string{
		filepath.Join(home, ".agents", "skills", "old.before-kitbag.20260102T030405.000000000Z-0"),
		filepath.Join(home, ".claude", "agents", "rev.md.before-kitbag.20260102T030405.000000000Z-0"),
		filepath.Join(home, ".codex", "prompts", "cmd.md.before-kitbag.20260102T030405.000000000Z-0"),
		filepath.Join(home, ".config", "opencode", "skills", "rel.before-kitbag.20260102T030405.000000000Z-0"),
		filepath.Join(home, ".gemini", "config", "skills", "rel.before-kitbag.20260102T030405.000000000Z-1"),
	}
	for _, p := range leftovers {
		must(t, host.MkdirAll(filepath.Dir(p), probeDirPerm))
		must(t, host.WriteAtomic(p, []byte("stale\n"), probeFilePerm))
	}

	r := Report{Checks: s.backupChecks(t.Context())}
	expects := make([]expect, 0, len(leftovers))
	for _, p := range leftovers {
		expects = append(expects, expect{rootBackupsID, p, "inspect unreferenced .before-kitbag.* leftovers", Warn})
	}
	assertChecks(t, r, []string{rootBackupsID}, expects, "CLAUDE.md.before-kitbag.")

	// Doctor must never delete anything automatically.
	for _, p := range leftovers {
		if _, err := host.Lstat(p); err != nil {
			t.Fatalf("leftover %s was removed or changed: %v", p, err)
		}
	}
}

func TestRootBackupsRespectsDisabledPrimitiveAndHosts(t *testing.T) {
	t.Parallel()
	manifest := `schema = 1
[skills]
dirs = ["skills"]
[targets.claude]
agent = "claude"
[targets.claude.primitives.skills]
enabled = false
[targets.opencode]
agent = "opencode"
[targets.opencode.instances.other]
dir = "~/.other-opencode"
hosts = ["other-host"]
`
	s, host := subjectWith(t, map[string]string{"KITBAG_HOST": "this-host"}, manifest)
	must(t, host.MkdirAll(filepath.Join(s.Repository, "skills"), probeDirPerm))
	home := testHome()
	must(t, host.MkdirAll(filepath.Join(home, ".claude", "skills"), probeDirPerm))
	must(t, host.WriteAtomic(filepath.Join(home, ".claude", "skills", "a.before-kitbag.1"), []byte("x"), probeFilePerm))
	must(t, host.MkdirAll(filepath.Join(home, ".other-opencode", "skills"), probeDirPerm))
	must(t, host.WriteAtomic(filepath.Join(home, ".other-opencode", "skills", "b.before-kitbag.1"), []byte("x"), probeFilePerm))

	assertChecks(t, Report{Checks: s.backupChecks(t.Context())}, []string{rootBackupsID}, []expect{
		{rootBackupsID, "no .before-kitbag.* entries", "", OK},
	})
}

func TestRootBackupsDistinguishesStateReferencedBackups(t *testing.T) {
	t.Parallel()
	s, host := subjectWith(t, nil, multiRootManifest)
	for _, dir := range []string{"skills", "commands", "agents"} {
		must(t, host.MkdirAll(filepath.Join(s.Repository, dir), probeDirPerm))
	}
	home := testHome()
	cmdPath := filepath.Join(home, ".claude", "commands", "review.md")
	originalBackup := cmdPath + ".before-kitbag.20260102T030405.000000000Z-0"
	must(t, host.MkdirAll(filepath.Dir(originalBackup), probeDirPerm))
	must(t, host.WriteAtomic(originalBackup, []byte("my own review cmd\n"), probeFilePerm))
	saveReferencedBackupState(t, s, cmdPath, originalBackup)

	// Referenced original backup alone must NOT warn or advise deletion.
	assertChecks(t, Report{Checks: s.backupChecks(t.Context())}, []string{rootBackupsID}, []expect{
		{rootBackupsID, originalBackup, "", OK},
	}, "remove unreferenced")

	// Adding an unreferenced leftover warns for the leftover without advising deletion of the referenced original.
	orphan := filepath.Join(home, ".config", "opencode", "skills", "rel.before-kitbag.20260102T030405.000000000Z-0")
	must(t, host.MkdirAll(filepath.Dir(orphan), probeDirPerm))
	must(t, host.WriteAtomic(orphan, []byte("stale\n"), probeFilePerm))
	assertChecks(t, Report{Checks: s.backupChecks(t.Context())}, []string{rootBackupsID}, []expect{
		{rootBackupsID, orphan, "unreferenced", Warn},
	})

	// When state is locked, doctor advises waiting for the running sync/daemon.
	must(t, s.Store.WithLock(func(*state.Session) error {
		assertChecks(t, Report{Checks: s.backupChecks(t.Context())}, []string{rootBackupsID}, []expect{
			{rootBackupsID, "state lock busy", "wait for the running sync or daemon", Warn},
		}, "after repairing state")
		return nil
	}))
}

func TestRootBackupsWarnsOnHistoryReferencedManagedCopies(t *testing.T) {
	t.Parallel()
	s, host := subjectWith(t, nil, multiRootManifest)
	for _, dir := range []string{"skills", "commands", "agents"} {
		must(t, host.MkdirAll(filepath.Join(s.Repository, dir), probeDirPerm))
	}
	home := testHome()
	skillPath := filepath.Join(home, ".config", "opencode", "skills", "a")
	oldCopy := skillPath + ".before-kitbag.20260102T030405.000000000Z-0"
	must(t, host.MkdirAll(oldCopy, probeDirPerm))
	must(t, host.WriteAtomic(filepath.Join(oldCopy, "SKILL.md"), []byte("name: a\n"), probeFilePerm))

	// Simulate KitBag 0.1.4 history referencing a previous managed copy inside a skill root.
	const digestLen = 64
	hash := "sha256:" + strings.Repeat("b", digestLen)
	owned := state.Target{
		Path:        skillPath,
		Kind:        state.Copy,
		SourcePath:  filepath.Join(s.Repository, "skills", "a"),
		SourceHash:  hash,
		WrittenHash: hash,
		Owners:      []state.Owner{{Primitive: "skills", AgentInstance: "opencode:opencode/default"}},
	}
	must(t, s.Store.WithLock(func(session *state.Session) error {
		return session.Save(state.Database{
			SchemaVersion: state.CurrentVersion,
			Targets:       []state.Target{owned},
			History: []state.AppliedPlan{{
				ID:        "20260102T030405.000000000Z-0",
				AppliedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
				Changes: []state.Change{{
					Path:     skillPath,
					Previous: &state.Previous{Kind: state.Copy, WrittenHash: hash, BackupPath: oldCopy, Managed: &owned},
				}},
			}},
		})
	}))

	// Must WARN even though history still references it (loadable duplicate in skill root).
	assertChecks(t, Report{Checks: s.backupChecks(t.Context())}, []string{rootBackupsID}, []expect{
		{rootBackupsID, oldCopy, "may contain local edits", Warn},
	})
}

func TestRootBackupsUnreferencedHintNotesOwnFilesAfterStateLoss(t *testing.T) {
	t.Parallel()
	s, host := subjectWith(t, nil, multiRootManifest)
	for _, dir := range []string{"skills", "commands", "agents"} {
		must(t, host.MkdirAll(filepath.Join(s.Repository, dir), probeDirPerm))
	}
	cmdBackup := filepath.Join(testHome(), ".claude", "commands", "review.md.before-kitbag.20260102T030405.000000000Z-0")
	must(t, host.MkdirAll(filepath.Dir(cmdBackup), probeDirPerm))
	must(t, host.WriteAtomic(cmdBackup, []byte("my own command\n"), probeFilePerm))

	assertChecks(t, Report{Checks: s.backupChecks(t.Context())}, []string{rootBackupsID}, []expect{
		{rootBackupsID, cmdBackup, "may be your own files", Warn},
	})
}

func saveReferencedBackupState(t *testing.T, s Service, cmdPath, originalBackup string) {
	t.Helper()
	const digestLen = 64
	hash := "sha256:" + strings.Repeat("a", digestLen)
	must(t, s.Store.WithLock(func(session *state.Session) error {
		return session.Save(state.Database{
			SchemaVersion: state.CurrentVersion,
			Targets: []state.Target{{
				Path:        cmdPath,
				Kind:        state.Copy,
				SourcePath:  filepath.Join(s.Repository, "commands", "review.md"),
				SourceHash:  hash,
				WrittenHash: hash,
				Owners:      []state.Owner{{Primitive: "commands", AgentInstance: "claude:claude/default"}},
			}},
			History: []state.AppliedPlan{{
				ID:        "20260102T030405.000000000Z-0",
				AppliedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
				Changes: []state.Change{{
					Path:     cmdPath,
					Previous: &state.Previous{Kind: state.Copy, WrittenHash: hash, BackupPath: originalBackup},
				}},
			}},
		})
	}))
}

type unreadableDirHost struct {
	*fake.Host
	blocked string
}

func (u unreadableDirHost) ReadDir(path string) ([]fs.DirEntry, error) {
	if path == u.blocked {
		return nil, fs.ErrPermission
	}
	return u.Host.ReadDir(path)
}

func TestRootBackupsReadErrorAndUnresolvableRoot(t *testing.T) {
	t.Parallel()
	s, host := subjectWith(t, nil, multiRootManifest)
	for _, dir := range []string{"skills", "commands", "agents"} {
		must(t, host.MkdirAll(filepath.Join(s.Repository, dir), probeDirPerm))
	}
	s.Host = unreadableDirHost{Host: host, blocked: filepath.Join(testHome(), ".claude", "skills")}
	assertChecks(t, Report{Checks: s.backupChecks(t.Context())}, []string{rootBackupsID}, []expect{
		{rootBackupsID, "cannot inspect managed roots", "permissions", Warn},
	}, "found .before-kitbag.* entries")

	// Relative CODEX_HOME makes root resolution fail; report a warning rather than silent omission.
	badSvc, badHost := subjectWith(t, map[string]string{"CODEX_HOME": "relative"}, "schema=1\n[skills]\ndirs=[\"skills\"]\n[targets.codex]\nagent=\"codex\"\n")
	must(t, badHost.MkdirAll(filepath.Join(badSvc.Repository, "skills"), probeDirPerm))
	assertChecks(t, Report{Checks: badSvc.backupChecks(t.Context())}, []string{rootBackupsID}, []expect{
		{rootBackupsID, "cannot resolve managed roots", "CODEX_HOME", Warn},
	})
}
