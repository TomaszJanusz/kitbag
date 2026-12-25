package apply_test

import (
	"errors"
	"io/fs"
	"path/filepath"
	"slices"
	"testing"

	"github.com/TomaszJanusz/kitbag/internal/core/apply"
	"github.com/TomaszJanusz/kitbag/internal/core/plan"
	"github.com/TomaszJanusz/kitbag/internal/core/state"
	"github.com/TomaszJanusz/kitbag/internal/platform"
	"github.com/TomaszJanusz/kitbag/internal/target"
)

type staticMerger struct{}

func (staticMerger) Merge(current, fragment []byte) ([]byte, error) {
	if len(current) == 0 {
		return fragment, nil
	}
	return append(append([]byte(nil), current...), fragment...), nil
}

func TestStaleRemovalDiscardsReproducibleEntries(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"link", "copy"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			verifyStaleRemovalDiscard(t, mode)
		})
	}
}

func verifyStaleRemovalDiscard(t *testing.T, mode string) {
	t.Helper()
	h, store := testHost(t)
	keep, drop, gen := declaration("a"), declaration("b"), declaration("CLAUDE.md")
	gen.Kind, gen.SourcePath, gen.Content = target.Generated, "", []byte("rendered\n")
	write(t, h, filepath.Join(keep.SourcePath, "SKILL.md"), "name: a\n")
	write(t, h, filepath.Join(drop.SourcePath, "SKILL.md"), "name: b\n")

	assertCode(t, run(t, h, store, request(keep, drop, gen), options(mode)), apply.OK)

	// Delete the source of b so link-mode b is dangling, then stop declaring b and CLAUDE.md.
	must(t, h.Remove(filepath.Join(drop.SourcePath, "SKILL.md")))
	must(t, h.Remove(drop.SourcePath))

	res := run(t, h, store, request(keep), options(mode))
	assertCode(t, res, apply.OK)
	const wantRemovals = 2
	if len(res.Changed) != wantRemovals || res.Changed[0].Kind != plan.Remove || res.Changed[1].Kind != plan.Remove {
		t.Fatalf("changed = %+v; want %d removals", res.Changed, wantRemovals)
	}
	assertOnlyEntries(t, h, "/home/instance", "a")
	assertDiscardedRemovalJournal(t, database(t, store), keep, drop, gen, mode)

	// Repeat sync is silent, and a later unmanaged file can still use its one-time backup.
	if repeat := run(t, h, store, request(keep), options(mode)); repeat.Code() != apply.OK || len(repeat.Changed) != 0 {
		t.Fatalf("repeat = %+v", repeat)
	}
	write(t, h, gen.Path, "hand-written\n")
	assertCode(t, run(t, h, store, request(keep, gen), options(mode)), apply.OK)
	content(t, h, gen.Path, "rendered\n")
}

func assertOnlyEntries(t *testing.T, h platform.FS, dir string, want ...string) {
	t.Helper()
	entries, err := h.ReadDir(dir)
	must(t, err)
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if !slices.Equal(names, want) {
		t.Fatalf("entries in %s = %v; want %v", dir, names, want)
	}
}

func assertDiscardedRemovalJournal(t *testing.T, db state.Database, keep, drop, gen target.Target, mode string) {
	t.Helper()
	if len(db.Targets) != 1 || db.Targets[0].Path != keep.Path {
		t.Fatalf("targets = %+v; want only %s", db.Targets, keep.Path)
	}
	wantLink := ""
	if mode == "link" {
		wantLink = drop.SourcePath
	}
	assertDiscardedEntry(t, db, drop.Path, state.Kind(mode), wantLink)
	assertDiscardedEntry(t, db, gen.Path, state.Generated, "")
}

func assertDiscardedEntry(t *testing.T, db state.Database, path string, wantKind state.Kind, wantLink string) {
	t.Helper()
	prev := lastJournaled(t, db, path)
	if prev == nil || prev.Managed == nil || prev.BackupPath != "" {
		t.Fatalf("%s journal = %+v; want managed discarded entry", path, prev)
	}
	if prev.Kind != wantKind || prev.LinkTarget != wantLink {
		t.Fatalf("%s journal = %+v; want kind=%s link=%q", path, prev, wantKind, wantLink)
	}
}

func TestStaleRemovalPreservesMergedSettingsBackup(t *testing.T) {
	t.Parallel()
	h, store := testHost(t)
	settings := declaration("settings.json")
	settings.Kind = target.Merged
	settings.SourcePath = ""
	settings.Content = []byte("managed\n")
	settings.Merger = staticMerger{}
	write(t, h, settings.Path, "local\n")

	assertCode(t, run(t, h, store, request(settings), options("link")), apply.OK)
	content(t, h, settings.Path, "local\nmanaged\n")

	// Removing a merged target keeps a backup because WrittenHash includes local keys.
	res := run(t, h, store, request(), options("link"))
	assertCode(t, res, apply.OK)
	if _, err := h.Lstat(settings.Path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("settings.json still present: %v", err)
	}
	prev := lastJournaled(t, database(t, store), settings.Path)
	if prev == nil || prev.Kind != state.Merged || prev.Managed == nil || prev.BackupPath == "" {
		t.Fatalf("merged removal journal = %+v; want backup path", prev)
	}
	content(t, h, prev.BackupPath, "local\nmanaged\n")
}

func TestStaleRemovalProtectsDriftedAndRetargetedEntries(t *testing.T) {
	t.Parallel()
	h, store := testHost(t)
	drifted, retargeted, replaced := declaration("drifted"), declaration("retargeted"), declaration("replaced")
	for _, d := range []target.Target{drifted, retargeted, replaced} {
		write(t, h, filepath.Join(d.SourcePath, "SKILL.md"), "repo")
	}
	drifted.Mode, retargeted.Mode, replaced.Mode = "copy", "link", "link"

	assertCode(t, run(t, h, store, request(drifted, retargeted, replaced), options("link")), apply.OK)

	// Drift the copy, retarget one link, and replace the other link with an identical real tree.
	write(t, h, filepath.Join(drifted.Path, "SKILL.md"), "local edit")
	must(t, h.Remove(retargeted.Path))
	must(t, h.Link("/foreign/skill", retargeted.Path))
	must(t, h.Remove(replaced.Path))
	write(t, h, filepath.Join(replaced.Path, "SKILL.md"), "repo")

	res := run(t, h, store, request(), options("link"))
	assertCode(t, res, apply.Conflict)
	const wantConflicts = 3
	if len(res.Changed) != 0 || len(res.Conflicts) != wantConflicts {
		t.Fatalf("report = %+v; want %d conflicts and 0 changes", res, wantConflicts)
	}
	content(t, h, filepath.Join(drifted.Path, "SKILL.md"), "local edit")
	if got, err := h.ReadLink(retargeted.Path); err != nil || got != "/foreign/skill" {
		t.Fatalf("retargeted = %q, %v", got, err)
	}
	content(t, h, filepath.Join(replaced.Path, "SKILL.md"), "repo")
	if names := siblings(t, h, "/home/instance"); len(names) != 0 {
		t.Fatalf("unexpected siblings: %v", names)
	}
}

func lastJournaled(t *testing.T, db state.Database, path string) *state.Previous {
	t.Helper()
	for i := len(db.History) - 1; i >= 0; i-- {
		for _, change := range db.History[i].Changes {
			if change.Path == path {
				return change.Previous
			}
		}
	}
	t.Fatalf("%s not journaled: %+v", path, db.History)
	return nil
}
