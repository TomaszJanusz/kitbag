package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/TomaszJanusz/kitbag/internal/core/service"
	"github.com/TomaszJanusz/kitbag/internal/platform"
	"github.com/TomaszJanusz/kitbag/internal/platform/unix"
)

func TestLaunchdDetachedRefreshHelper(t *testing.T) {
	t.Parallel()
	if idx := slices.Index(os.Args, "--launchd-refresh-exec"); idx >= 0 {
		os.Exit(run(runtime.GOOS, newHost(), os.Args[idx+1:], os.Stdout, os.Stderr))
	}
	if !slices.Contains(os.Args, "--launchd-refresh-probe") {
		return
	}
	host := newHost()
	dirs, err := host.Dirs()
	if err != nil {
		os.Exit(1)
	}
	wrapper, ok := host.LookupEnv("KITBAG_TEST_WRAPPER")
	if !ok {
		os.Exit(1)
	}
	configPath := filepath.Join(dirs.Config, "config.toml")
	_, err = (service.Service{Host: host, Config: configPath}).AutoRefresh(context.Background(), "0.1.5", time.Now(), func() error {
		return platform.DetachServiceRefresh(wrapper, configPath, dirs.LogDir)
	})
	if err != nil {
		os.Exit(1)
	}
	os.Exit(0)
}

func TestLaunchdDetachedRefreshAsyncBootout(t *testing.T) {
	t.Parallel()
	t.Run("waits-for-bootout-and-bootstraps", func(t *testing.T) {
		t.Parallel()
		f, host, plist, pendingPath := setupDetachedLaunchdFixture(t, false)
		runDetachedProbe(t, f)
		waitForFileAbsent(t, host, pendingPath)
		assertFileExists(t, filepath.Join(f.home, ".loaded"))
		calls := readText(t, filepath.Join(f.home, "supervisor-calls"))
		if strings.Contains(calls, "kickstart") || !strings.Contains(calls, "bootout") || !strings.Contains(calls, "bootstrap") {
			t.Fatalf("unexpected launchctl calls:\n%s", calls)
		}
		if !strings.Contains(readText(t, plist), "KeepAlive") {
			t.Fatalf("plist was not refreshed:\n%s", readText(t, plist))
		}
	})

	t.Run("failed-bootstrap-keeps-pending-and-refresh-repairs", func(t *testing.T) {
		t.Parallel()
		f, host, _, pendingPath := setupDetachedLaunchdFixture(t, true)
		runDetachedProbe(t, f)
		dirs, err := host.Dirs()
		if err != nil {
			t.Fatal(err)
		}
		waitForFileContains(t, filepath.Join(dirs.LogDir, "service.refresh.log"), "bootstrap")
		assertFileExists(t, pendingPath)
		if _, statErr := os.Stat(filepath.Join(f.home, ".loaded")); statErr == nil {
			t.Fatal("job unexpectedly loaded when bootstrap failed")
		}
		// Once bootstrap works again, explicit kitbag service refresh repairs it.
		if err = os.Remove(filepath.Join(f.home, ".fail-bootstrap")); err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(t.Context(), mustSelf(t), "-test.run=^TestLaunchdDetachedRefreshHelper$", "--", "--launchd-refresh-exec", "--config", filepath.Join(dirs.Config, "config.toml"), "service", "refresh") //nolint:gosec // G204: test binary with fixed arguments.
		cmd.Env = f.env
		if out, runErr := cmd.CombinedOutput(); runErr != nil {
			t.Fatalf("repair refresh failed: %v\n%s", runErr, out)
		}
		assertFileExists(t, filepath.Join(f.home, ".loaded"))
		if _, statErr := os.Stat(pendingPath); !os.IsNotExist(statErr) {
			t.Fatalf("pending marker was not cleared: %v", statErr)
		}
	})
}

func setupDetachedLaunchdFixture(t *testing.T, failBootstrap bool) (daemonFixture, *unix.Host, string, string) {
	t.Helper()
	f := newDaemonFixture(t)
	writeDetachedScripts(t, &f, failBootstrap)
	host := newStaticLaunchdHost(f.lookup)
	s := service.Service{Host: host}
	options, err := s.Current("daemon", service.DefaultInterval)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Install(t.Context(), options, false); err != nil {
		t.Fatal(err)
	}
	layout, err := host.ServiceLayout()
	if err != nil {
		t.Fatal(err)
	}
	plist := filepath.Join(layout.Directory, platform.ServiceLabel+".plist")
	f.write(t, plist, "<!-- stale plist -->")
	dirs, err := host.Dirs()
	if err != nil {
		t.Fatal(err)
	}
	return f, host, plist, filepath.Join(dirs.State, "service-refresh-pending.json")
}

func writeDetachedScripts(t *testing.T, f *daemonFixture, failBootstrap bool) {
	t.Helper()
	stub := filepath.Join(f.home, "bin", "launchctl")
	f.writeExecutable(t, stub, asyncLaunchctlScript)
	wrapper := filepath.Join(f.home, "bin", "kitbag-wrapper")
	f.writeExecutable(t, wrapper, "#!/bin/sh\nexec '"+strings.ReplaceAll(mustSelf(t), "'", "'\"'\"'")+"' -test.run=^TestLaunchdDetachedRefreshHelper$ -- --launchd-refresh-exec \"$@\"\n")
	for i, entry := range f.env {
		if strings.HasPrefix(entry, "PATH=") {
			f.env[i] = "PATH=" + filepath.Dir(stub) + ":" + strings.TrimPrefix(entry, "PATH=")
		}
	}
	f.env = append(f.env, "KITBAG_TEST_WRAPPER="+wrapper)
	f.write(t, filepath.Join(f.home, ".loaded"), "1\n")
	if failBootstrap {
		f.write(t, filepath.Join(f.home, ".fail-bootstrap"), "1\n")
	}
}

func newStaticLaunchdHost(lookup func(string) (string, bool)) *unix.Host {
	loaded := false
	return unix.New(unix.WithEnv(lookup), unix.WithServiceRunner(func(_ context.Context, _ string, args, _ []string) (string, int, error) {
		switch args[0] {
		case "bootout":
			loaded = false
		case "bootstrap":
			loaded = true
		case "print":
			if !loaded {
				return "", 113, nil
			}
		}
		return "state = running\n\tlast exit code = (never exited)", 0, nil
	}))
}

func runDetachedProbe(t *testing.T, f daemonFixture) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), mustSelf(t), "-test.run=^TestLaunchdDetachedRefreshHelper$", "--", "--launchd-refresh-probe") //nolint:gosec // G204: test binary with fixed arguments.
	cmd.Env = f.env
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("probe failed: %v\n%s", err, out)
	}
}

func mustSelf(t *testing.T) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return exe
}

func waitForFileAbsent(t *testing.T, host platform.Host, path string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := host.Lstat(path); os.IsNotExist(err) {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("file still present after timeout: %s", path)
}

func waitForFileContains(t *testing.T, path, needle string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		data, err := os.ReadFile(path) //nolint:gosec // G304: test temp file.
		if err == nil && strings.Contains(string(data), needle) {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	data, readErr := os.ReadFile(path) //nolint:gosec // G304: test temp file.
	t.Fatalf("timeout waiting for %q in %s (got %q, err=%v)", needle, path, string(data), readErr)
}

func assertFileExists(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("expected file %s: %v", path, err)
	}
}

func readText(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path) //nolint:gosec // G304: test temp file.
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

const asyncLaunchctlScript = `#!/bin/sh
printf 'launchctl %s\n' "$*" >> "$HOME/supervisor-calls"
case "$1" in
print-disabled)
  exit 0;;
print)
  if [ -f "$HOME/.dying" ]; then
    count=$(cat "$HOME/.dying")
    if [ "$count" -gt 1 ]; then
      printf '%d\n' $((count - 1)) > "$HOME/.dying"
    else
      rm -f "$HOME/.dying" "$HOME/.loaded"
    fi
    printf 'state = running\n\tlast exit code = (never exited)\n'
    exit 0
  fi
  if [ ! -f "$HOME/.loaded" ]; then exit 113; fi
  printf 'state = running\n\tlast exit code = (never exited)\n';;
bootout)
  if [ ! -f "$HOME/.loaded" ]; then exit 113; fi
  printf '2\n' > "$HOME/.dying";;
kickstart)
  # Kickstarting a dying job succeeds on launchd without preventing teardown.
  exit 0;;
bootstrap)
  if [ -f "$HOME/.fail-bootstrap" ]; then exit 5; fi
  rm -f "$HOME/.dying"
  touch "$HOME/.loaded";;
enable|disable)
  exit 0;;
*)
  exit 64;;
esac
`
