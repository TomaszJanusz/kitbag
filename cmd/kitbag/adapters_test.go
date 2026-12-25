package main

import (
	"context"
	"fmt"
	"io/fs"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/TomaszJanusz/kitbag/internal/core/doctor"
	"github.com/TomaszJanusz/kitbag/internal/core/plan"
	"github.com/TomaszJanusz/kitbag/internal/core/state"
	"github.com/TomaszJanusz/kitbag/internal/platform/fake"
	"github.com/TomaszJanusz/kitbag/internal/target"
	"github.com/TomaszJanusz/kitbag/internal/vcs"
	"github.com/TomaszJanusz/kitbag/pkg/manifest"
)

func TestCLIAdaptersSharedSkills(t *testing.T) {
	t.Parallel()
	h := fake.New(fake.WithEnv(map[string]string{"HOME": "/home/user"}))
	if err := h.MkdirAll("/repo/skills/alpha", 0o700); err != nil {
		t.Fatal(err)
	}
	if err := h.WriteAtomic("/repo/skills/alpha/SKILL.md", []byte("Alpha.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	m := &manifest.Manifest{Schema: 1, Skills: &manifest.Skills{Dirs: []string{"skills"}}, Targets: map[string]manifest.Target{
		"codex": {Agent: "codex"}, "gemini": {Agent: "gemini"}, "opencode": {Agent: "opencode"},
	}}
	var warnings []string
	c := commandLine{host: h}
	adapters, err := c.adapters(m, &warnings)
	if err != nil {
		t.Fatal(err)
	}
	req := plan.Request{Manifest: m, Repository: "/repo", Adapters: adapters, State: state.Database{SchemaVersion: state.CurrentVersion}}
	declarations, err := plan.Declarations(h, req)
	if err != nil {
		t.Fatal(err)
	}
	checkSharedSkillOwners(t, declarations)
	// Different sources at the shared destination must remain a hard error.
	req.Adapters = append(req.Adapters, adapterFunc(func(manifest.FileSystem, string, *manifest.Manifest) ([]target.Target, error) {
		return []target.Target{{Path: "/home/user/.agents/skills/alpha", SourcePath: "/repo/other/alpha", Kind: target.Materialized, Owners: []state.Owner{{Primitive: "skills", AgentInstance: "other/default"}}}}, nil
	}))
	if _, err = plan.Declarations(h, req); err == nil || !strings.Contains(err.Error(), "conflicting declarations") {
		t.Fatalf("source conflict accepted: %v", err)
	}
}

func checkSharedSkillOwners(t *testing.T, declarations []target.Target) {
	t.Helper()
	if len(declarations) != 2 {
		t.Fatalf("declarations: %+v", declarations)
	}
	shared := declarations[0]
	if shared.Path != "/home/user/.agents/skills/alpha" || len(shared.Owners) != 2 {
		t.Fatalf("shared owners: %+v", shared)
	}
	if shared.Owners[0].AgentInstance != "codex:codex/default" || shared.Owners[1].AgentInstance != "gemini:gemini/default" {
		t.Fatalf("wrong owners: %+v", shared.Owners)
	}
	native := declarations[1]
	if native.Path != "/home/user/.config/opencode/skills/alpha" || native.Mode != "copy" {
		t.Fatalf("OpenCode skill: %+v", native)
	}
}

// TestAgentHomesCoverAdapters keeps the injected table in step with the
// adapter switch: every kind with an adapter resolves, every other kind is
// unsupported, and resolution follows each adapter's relocation variable.
func TestAgentHomesCoverAdapters(t *testing.T) {
	t.Parallel()
	home := "/home/user"
	h := fake.New(fake.WithEnv(map[string]string{
		"HOME": home, "CLAUDE_CONFIG_DIR": "/srv/claude", "CODEX_HOME": "/srv/codex",
		"GEMINI_CLI_HOME": "/srv/gemini", "XDG_CONFIG_HOME": "/srv/xdg",
	}))
	want := map[string]string{
		"claude": "/srv/claude", "codex": "/srv/codex", "gemini": "/srv/gemini/.gemini",
		"opencode": "/srv/xdg/opencode", "generic": "",
	}
	c := commandLine{host: h}
	for _, agent := range []string{"claude", "codex", "cursor", "gemini", "opencode", "copilot", "windsurf", "generic"} {
		_, adapterErr := c.agentAdapter(agent, home, &[]string{})
		dir, err := agentHomes().Home(h, agent)
		expected, supported := want[agent]
		if (adapterErr == nil) != supported || (err == nil) != supported || dir != expected {
			t.Errorf("%s: dir %q err %v, adapter err %v", agent, dir, err, adapterErr)
		}
	}
}

const adapterParityManifest = `schema = 1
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
[targets.gemini]
agent = "gemini"
[targets.opencode]
agent = "opencode"
[targets.agy]
agent = "generic"
[targets.agy.instances.main]
dir = "~/.gemini/config"
roots = { skills = "~/.gemini/config/skills", commands = "~/.gemini/config/commands", agents = "~/.gemini/config/agents" }
`

const adapterParityRepo = "/home/user/checkout"

// TestDoctorRootBackupsCoversAdapterRoots fails if any adapter adds or changes
// a default skills/commands/agents root without updating doctor's root scan.
func TestDoctorRootBackupsCoversAdapterRoots(t *testing.T) {
	t.Parallel()
	h := fake.New(fake.WithEnv(map[string]string{"HOME": "/home/user"}))
	seedAdapterParityRepo(t, h)
	m, err := manifest.Load(h, filepath.Join(adapterParityRepo, "kitbag.toml"))
	if err != nil {
		t.Fatal(err)
	}
	probes := seedAdapterRootProbes(t, h, adapterCollectionRoots(t, h, m))
	store, err := state.New(h, h, state.Options{})
	if err != nil {
		t.Fatal(err)
	}
	svc := doctor.Service{
		Host: h, Store: store, Repository: adapterParityRepo, Version: "1.0.0", Homes: agentHomes(), Offline: true,
		Open: func(context.Context) (vcs.Backend, vcs.Resolution, error) {
			return nil, vcs.Resolution{}, fs.ErrNotExist
		},
		VersionProbe: func(context.Context, string) (string, error) { return "1.0.0", nil },
	}
	check := findRootBackupsCheck(t, svc.Run(t.Context()))
	if check.Status != doctor.Warn {
		t.Fatalf("root-backups = %+v; want WARN", check)
	}
	for _, probe := range probes {
		if !strings.Contains(check.Message, probe) {
			t.Errorf("doctor root-backups missed adapter root probe %s: %s", probe, check.Message)
		}
	}
}

func seedAdapterParityRepo(t *testing.T, h *fake.Host) {
	t.Helper()
	const (
		dirPerm  fs.FileMode = 0o700
		filePerm fs.FileMode = 0o600
	)
	for file, body := range map[string]string{
		"kitbag.toml":       adapterParityManifest,
		"skills/a/SKILL.md": "Skill A.\n",
		"commands/build.md": "Build.\n",
		"agents/review.md":  "Review.\n",
	} {
		full := filepath.Join(adapterParityRepo, filepath.FromSlash(file))
		if err := h.MkdirAll(filepath.Dir(full), dirPerm); err != nil {
			t.Fatal(err)
		}
		if err := h.WriteAtomic(full, []byte(body), filePerm); err != nil {
			t.Fatal(err)
		}
	}
}

func seedAdapterRootProbes(t *testing.T, h *fake.Host, roots []string) []string {
	t.Helper()
	const (
		dirPerm  fs.FileMode = 0o700
		filePerm fs.FileMode = 0o600
	)
	probes := make([]string, 0, len(roots))
	for i, root := range roots {
		probe := filepath.Join(root, fmt.Sprintf("probe-%d.before-kitbag.1", i))
		if err := h.MkdirAll(root, dirPerm); err != nil {
			t.Fatal(err)
		}
		if err := h.WriteAtomic(probe, []byte("stale\n"), filePerm); err != nil {
			t.Fatal(err)
		}
		probes = append(probes, probe)
	}
	return probes
}

func adapterCollectionRoots(t *testing.T, h *fake.Host, m *manifest.Manifest) []string {
	t.Helper()
	var warnings []string
	c := commandLine{host: h}
	adapters, err := c.adapters(m, &warnings)
	if err != nil {
		t.Fatal(err)
	}
	req := plan.Request{Manifest: m, Repository: adapterParityRepo, Adapters: adapters, State: state.Database{SchemaVersion: state.CurrentVersion}}
	decls, err := plan.Declarations(h, req)
	if err != nil {
		t.Fatal(err)
	}
	roots := map[string]bool{}
	for _, d := range decls {
		for _, o := range d.Owners {
			if o.Primitive == "skills" || o.Primitive == "commands" || o.Primitive == "agents" {
				roots[filepath.Dir(d.Path)] = true
			}
		}
	}
	return slices.Sorted(maps.Keys(roots))
}

func findRootBackupsCheck(t *testing.T, report doctor.Report) doctor.Check {
	t.Helper()
	for _, check := range report.Checks {
		if check.ID == "root-backups" {
			return check
		}
	}
	t.Fatalf("missing doctor check root-backups: %+v", report)
	return doctor.Check{}
}
