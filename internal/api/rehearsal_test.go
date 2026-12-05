//go:build darwin || linux

package api

import (
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestRehearsalReadsVersionEnvelope(t *testing.T) {
	t.Parallel()
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("the Linux rehearsal requires Python 3")
	}
	root, listener := rehearsalEndpoint(t)
	done := make(chan error, 1)
	go func() {
		conn, acceptErr := listener.Accept()
		if acceptErr != nil {
			done <- acceptErr
			return
		}
		serveConnection(t.Context(), conn, Handlers{Token: strings.Repeat("a", tokenLength), ToolVersion: "0.1.3"})
		done <- nil
	}()
	cmd := exec.CommandContext(t.Context(), python, "-", "version.get")
	cmd.Stdin = strings.NewReader(rehearsalPython(t))
	cmd.Env = []string{"HOME=" + root, "XDG_STATE_HOME=" + root + "/state", "XDG_RUNTIME_DIR=" + root + "/run", "PATH=/usr/bin:/bin"}
	data, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("passive version probe: %v: %s", err, data)
	}
	if err = <-done; err != nil {
		t.Fatal(err)
	}
	var info VersionInfo
	if err = json.Unmarshal(data, &info); err != nil || info.ToolVersion != "0.1.3" {
		t.Fatalf("probe did not unwrap the production response: %s (%v)", data, err)
	}
}

func rehearsalPython(t *testing.T) string {
	t.Helper()
	script, err := os.ReadFile("../../scripts/upgrade-rehearsal.sh")
	if err != nil {
		t.Fatal(err)
	}
	_, rest, found := strings.Cut(string(script), "python3 - \"$1\" <<'PY'\n")
	if !found {
		t.Fatal("rehearsal API probe not found")
	}
	program, _, found := strings.Cut(rest, "\nPY\n")
	if !found {
		t.Fatal("rehearsal API probe has no terminator")
	}
	return program
}

func rehearsalEndpoint(t *testing.T) (string, net.Listener) {
	t.Helper()
	// Keep Unix socket paths below Darwin's limit, regardless of test names.
	root, err := os.MkdirTemp("/tmp", "kitbag-rpc-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if cleanupErr := os.RemoveAll(root); cleanupErr != nil {
			t.Error(cleanupErr)
		}
	})
	for _, dir := range []string{"state/kitbag", "run/kitbag"} {
		if err = os.MkdirAll(filepath.Join(root, dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err = os.WriteFile(filepath.Join(root, "state/kitbag/api-token"), []byte(strings.Repeat("a", tokenLength)), 0o600); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("unix", filepath.Join(root, "run/kitbag/api-v1.sock"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeQuiet(listener) })
	return root, listener
}
