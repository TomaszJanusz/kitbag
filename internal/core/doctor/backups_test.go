package doctor

import (
	"path/filepath"
	"testing"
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
		expects = append(expects, expect{rootBackupsID, p, "remove stale .before-kitbag.* entries", Warn})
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
