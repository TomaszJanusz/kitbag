package unix

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TomaszJanusz/kitbag/internal/core/service"
	"github.com/TomaszJanusz/kitbag/internal/platform"
)

type fakeLaunchctl struct {
	onBootout        func()
	calls            []string
	bootoutCode      int
	bootoutPolls     int
	dyingPolls       int
	bootstrapCode    int
	kickstartCode    int
	mu               sync.Mutex
	loaded           bool
	stayLoaded       bool
	printBlocks      bool
	bootstrapNoLoad  bool
	kickstartUnloads bool
}

func (f *fakeLaunchctl) run(ctx context.Context, name string, args, _ []string) (string, int, error) {
	if err := ctx.Err(); err != nil {
		return "", 0, err
	}
	f.mu.Lock()
	f.calls = append(f.calls, name+" "+strings.Join(args, " "))
	block := args[0] == "print" && f.printBlocks
	f.mu.Unlock()
	if block {
		<-ctx.Done()
		return "", 0, ctx.Err()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	switch args[0] {
	case "print-disabled":
		return "", 0, nil
	case "print":
		return f.handlePrint()
	case "bootout":
		return f.handleBootout()
	case "kickstart":
		return f.handleKickstart()
	case "bootstrap":
		return f.handleBootstrap()
	default:
		return "", 0, nil
	}
}

func (f *fakeLaunchctl) handleBootout() (string, int, error) {
	if !f.loaded {
		return "", missingService, nil
	}
	if f.onBootout != nil {
		f.onBootout()
	}
	code := f.bootoutCode
	if f.stayLoaded {
		return "", code, nil
	}
	if f.bootoutPolls > 0 {
		f.dyingPolls = f.bootoutPolls
		return "", code, nil
	}
	f.loaded = false
	return "", code, nil
}

func (f *fakeLaunchctl) handleKickstart() (string, int, error) {
	if f.kickstartUnloads {
		f.loaded = false
	}
	return "", f.kickstartCode, nil
}

func (f *fakeLaunchctl) handleBootstrap() (string, int, error) {
	if f.bootstrapCode != 0 {
		return "", f.bootstrapCode, nil
	}
	if !f.bootstrapNoLoad {
		f.loaded = true
		f.dyingPolls = 0
	}
	return "", 0, nil
}

func (f *fakeLaunchctl) handlePrint() (string, int, error) {
	if !f.loaded {
		return "", 113, nil
	}
	if f.dyingPolls > 0 {
		f.dyingPolls--
		if f.dyingPolls == 0 {
			f.loaded = false
		}
		return "state = running\n\tlast exit code = (never exited)", 0, nil
	}
	return "state = running\n\tlast exit code = (never exited)", 0, nil
}

func (f *fakeLaunchctl) isLoaded() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.loaded
}

func (f *fakeLaunchctl) history() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

func testLaunchdHost(t *testing.T, ctl *fakeLaunchctl) *Host {
	t.Helper()
	home := t.TempDir()
	bin := filepath.Join(home, "bin", "kitbag")
	h := New(WithEnv(func(key string) (string, bool) {
		value, ok := map[string]string{"HOME": home, "USER": "testing"}[key]
		return value, ok
	}), WithExecutable(func() (string, error) {
		return bin, nil
	}), WithServiceRunner(ctl.run))
	if err := h.MkdirAll(filepath.Dir(bin), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := h.WriteAtomic(bin, []byte("binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	return h
}

func TestLaunchdStopWaitsForAsyncBootoutBeforeStart(t *testing.T) {
	t.Parallel()
	ctl := &fakeLaunchctl{loaded: true, bootoutPolls: 2}
	h := testLaunchdHost(t, ctl)
	if err := h.ServiceControl(t.Context(), "stop", false); err != nil {
		t.Fatal(err)
	}
	if ctl.isLoaded() {
		t.Fatal("stop returned while service was still loaded")
	}
	if err := h.ServiceControl(t.Context(), "start", false); err != nil {
		t.Fatal(err)
	}
	if !ctl.isLoaded() {
		t.Fatal("service is not loaded after stop+start")
	}
	calls := strings.Join(ctl.history(), "\n")
	if strings.Contains(calls, "kickstart") || !strings.Contains(calls, "launchctl bootstrap") {
		t.Fatalf("expected bootout -> wait -> bootstrap without kickstart:\n%s", calls)
	}
}

func TestLaunchdStopFailsWhenBootoutNeverUnloads(t *testing.T) {
	t.Parallel()
	ctl := &fakeLaunchctl{loaded: true, stayLoaded: true}
	h := testLaunchdHost(t, ctl)
	ctx, cancel := context.WithTimeout(t.Context(), 150*time.Millisecond)
	defer cancel()
	if err := h.ServiceControl(ctx, "stop", false); err == nil {
		t.Fatal("stop succeeded even though launchd kept the job loaded")
	}
}

func TestLaunchdStartBootstrapsWhenKickstartRacesUnload(t *testing.T) {
	t.Parallel()
	ctl := &fakeLaunchctl{loaded: true, kickstartUnloads: true}
	h := testLaunchdHost(t, ctl)
	if err := h.ServiceControl(t.Context(), "start", false); err != nil {
		t.Fatal(err)
	}
	if !ctl.isLoaded() {
		t.Fatal("start returned nil while job unloaded during kickstart")
	}
	if !strings.Contains(strings.Join(ctl.history(), "\n"), "launchctl bootstrap") {
		t.Fatalf("expected bootstrap fallback:\n%s", strings.Join(ctl.history(), "\n"))
	}
}

func TestLaunchdStartFailsWhenBootstrapLeavesUnloaded(t *testing.T) {
	t.Parallel()
	ctl := &fakeLaunchctl{loaded: false, bootstrapNoLoad: true}
	h := testLaunchdHost(t, ctl)
	if err := h.ServiceControl(t.Context(), "start", false); err == nil {
		t.Fatal("start succeeded even though job was not loaded after bootstrap")
	}
}

func TestLaunchdRefreshAndRecoverWithAsyncBootout(t *testing.T) {
	t.Parallel()
	t.Run("explicit-refresh", func(t *testing.T) {
		t.Parallel()
		ctl := &fakeLaunchctl{}
		h := testLaunchdHost(t, ctl)
		s := installLaunchdDaemon(t, h)
		ctl.mu.Lock()
		ctl.calls = nil
		ctl.bootoutPolls = 2
		ctl.mu.Unlock()
		res, err := s.Refresh(t.Context(), service.RefreshRequest{DaemonVersion: "0.1.3", BinaryVersion: "0.1.5", Running: true})
		if err != nil {
			t.Fatal(err)
		}
		if !res.Changed || !res.RestartNeeded || !ctl.isLoaded() {
			t.Fatalf("res=%+v loaded=%t calls=%v", res, ctl.isLoaded(), ctl.history())
		}
		assertNoPendingMarker(t, h)
	})

	t.Run("client-recover-version", func(t *testing.T) {
		t.Parallel()
		ctl := &fakeLaunchctl{}
		h := testLaunchdHost(t, ctl)
		s := installLaunchdDaemon(t, h)
		ctl.mu.Lock()
		ctl.calls = nil
		ctl.bootoutPolls = 2
		ctl.mu.Unlock()
		now := time.Date(2026, 12, 25, 14, 43, 57, 0, time.UTC)
		pending, err := s.RecoverVersion(t.Context(), service.RefreshRequest{DaemonVersion: "0.1.3", BinaryVersion: "0.1.5", Running: true}, now)
		if err != nil {
			t.Fatal(err)
		}
		if !pending || !ctl.isLoaded() {
			t.Fatalf("pending=%t loaded=%t calls=%v", pending, ctl.isLoaded(), ctl.history())
		}
		calls := strings.Join(ctl.history(), "\n")
		if strings.Contains(calls, "kickstart") || !strings.Contains(calls, "launchctl bootstrap") {
			t.Fatalf("expected bootstrap after bootout:\n%s", calls)
		}
		assertNoPendingMarker(t, h)
	})
}

func TestLaunchdFailedRecoverKeepsPendingAndRefreshRepairs(t *testing.T) {
	t.Parallel()
	ctl := &fakeLaunchctl{}
	h := testLaunchdHost(t, ctl)
	s := installLaunchdDaemon(t, h)
	ctl.mu.Lock()
	ctl.bootstrapCode = 5
	ctl.bootoutPolls = 1
	ctl.mu.Unlock()

	now := time.Date(2026, 12, 25, 14, 43, 57, 0, time.UTC)
	pending, err := s.RecoverVersion(t.Context(), service.RefreshRequest{DaemonVersion: "0.1.3", BinaryVersion: "0.1.5", Running: true}, now)
	if pending || err == nil {
		t.Fatalf("expected recovery failure, got pending=%t err=%v", pending, err)
	}
	assertRecoveryMarkerHasError(t, h)
	assertUnloadedStaleStatus(t, s)
	assertSurfacedRecoveryError(t, s, now.Add(5*time.Second))

	ctl.mu.Lock()
	ctl.bootstrapCode = 0
	ctl.mu.Unlock()
	res, err := s.Refresh(t.Context(), service.RefreshRequest{BinaryVersion: "0.1.5"})
	if err != nil || !res.Changed || !res.RestartNeeded || !ctl.isLoaded() {
		t.Fatalf("refresh did not repair pending restart: res=%+v loaded=%t err=%v", res, ctl.isLoaded(), err)
	}
	assertNoPendingMarker(t, h)
}

func assertUnloadedStaleStatus(t *testing.T, s service.Service) {
	t.Helper()
	report, err := s.Status(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !report.Installed || report.Loaded || report.Active || !report.Enabled || !report.Stale {
		t.Fatalf("expected installed+enabled+unloaded+stale after failed restart, got %+v", report)
	}
}

func assertSurfacedRecoveryError(t *testing.T, s service.Service, at time.Time) {
	t.Helper()
	pending, err := s.RecoverVersion(t.Context(), service.RefreshRequest{BinaryVersion: "0.1.5"}, at)
	if pending || err == nil || !strings.Contains(err.Error(), "previous automatic service recovery failed") {
		t.Fatalf("expected surfaced previous error, got pending=%t err=%v", pending, err)
	}
}

func TestLaunchdRefreshLeavesDeliberatelyBootedOutServiceStopped(t *testing.T) {
	t.Parallel()
	ctl := &fakeLaunchctl{}
	h := testLaunchdHost(t, ctl)
	s := installLaunchdDaemon(t, h)
	// User deliberately boots out the job (no pending marker written).
	ctl.mu.Lock()
	ctl.loaded = false
	ctl.calls = nil
	ctl.mu.Unlock()

	res, err := s.Refresh(t.Context(), service.RefreshRequest{BinaryVersion: "0.1.5"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Changed || ctl.isLoaded() || slices.ContainsFunc(ctl.history(), func(c string) bool { return strings.Contains(c, "bootstrap") || strings.Contains(c, "kickstart") }) {
		t.Fatalf("refresh started a deliberately booted-out service: res=%+v loaded=%t calls=%v", res, ctl.isLoaded(), ctl.history())
	}
}

func installLaunchdDaemon(t *testing.T, h *Host) service.Service {
	t.Helper()
	s := service.Service{Host: h}
	options, err := s.Current("daemon", service.DefaultInterval)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Install(t.Context(), options, false); err != nil {
		t.Fatal(err)
	}
	return s
}

func assertNoPendingMarker(t *testing.T, h *Host) {
	t.Helper()
	dirs, err := h.Dirs()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = h.Lstat(filepath.Join(dirs.State, "service-refresh-pending.json")); err == nil {
		t.Fatal("service-refresh-pending.json still present after successful refresh")
	}
}

func assertRecoveryMarkerHasError(t *testing.T, h *Host) {
	t.Helper()
	dirs, err := h.Dirs()
	if err != nil {
		t.Fatal(err)
	}
	data, err := h.ReadFile(filepath.Join(dirs.State, "service-version-recovery.json"))
	if err != nil {
		t.Fatal(err)
	}
	var marker struct {
		Error string `json:"error"`
	}
	if err = json.Unmarshal(data, &marker); err != nil || marker.Error == "" {
		t.Fatalf("expected error in recovery marker, got %s (%v)", data, err)
	}
}

var _ platform.Host = (*Host)(nil)

func TestLaunchdStopTimeoutCoversExitTimeout(t *testing.T) {
	t.Parallel()
	const launchdDefaultExitTimeout = 20 * time.Second
	if launchdStopTimeout < launchdDefaultExitTimeout {
		t.Fatalf("launchdStopTimeout = %s, must be at least launchd ExitTimeOut (%s)", launchdStopTimeout, launchdDefaultExitTimeout)
	}
}

func TestLaunchdStopTimeoutDuringPrintReportsStillLoaded(t *testing.T) {
	t.Parallel()
	ctl := &fakeLaunchctl{loaded: true, stayLoaded: true, printBlocks: true}
	h := testLaunchdHost(t, ctl)
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	err := h.ServiceControl(ctx, "stop", false)
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "still loaded after") {
		t.Fatalf("expected still-loaded timeout error, got %v", err)
	}
}

func TestLaunchdStopHandlesNonZeroBootoutWhenUnloading(t *testing.T) {
	t.Parallel()
	t.Run("exit-36-unloads", func(t *testing.T) {
		t.Parallel()
		const inProgress = 36
		ctl := &fakeLaunchctl{loaded: true, bootoutCode: inProgress, bootoutPolls: 2}
		h := testLaunchdHost(t, ctl)
		if err := h.ServiceControl(t.Context(), "stop", false); err != nil {
			t.Fatalf("stop failed on EINPROGRESS bootout that unloaded: %v", err)
		}
		if ctl.isLoaded() {
			t.Fatal("job remained loaded")
		}
		if err := h.ServiceControl(t.Context(), "start", false); err != nil || !ctl.isLoaded() {
			t.Fatalf("start after EINPROGRESS bootout: err=%v loaded=%t", err, ctl.isLoaded())
		}
	})

	t.Run("exit-36-stays-loaded", func(t *testing.T) {
		t.Parallel()
		const inProgress = 36
		ctl := &fakeLaunchctl{loaded: true, bootoutCode: inProgress, stayLoaded: true}
		h := testLaunchdHost(t, ctl)
		ctx, cancel := context.WithTimeout(t.Context(), 80*time.Millisecond)
		defer cancel()
		err := h.ServiceControl(ctx, "stop", false)
		if err == nil || !strings.Contains(err.Error(), "exit 36") || !strings.Contains(err.Error(), "still loaded") {
			t.Fatalf("expected error with exit 36 and still loaded, got %v", err)
		}
	})
}

func TestLaunchdStartFallsBackToBootstrapWhenKickstartReportsMissing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		code    int
		wantErr bool
	}{
		{"exit-113", missingService, false},
		{"exit-3", noSuchProcess, false},
		{"exit-1", 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctl := &fakeLaunchctl{loaded: true, kickstartUnloads: !tc.wantErr, kickstartCode: tc.code}
			h := testLaunchdHost(t, ctl)
			err := h.ServiceControl(t.Context(), "start", false)
			if (err != nil) != tc.wantErr {
				t.Fatalf("start err=%v wantErr=%t", err, tc.wantErr)
			}
			if !tc.wantErr && (!ctl.isLoaded() || !strings.Contains(strings.Join(ctl.history(), "\n"), "launchctl bootstrap")) {
				t.Fatalf("expected bootstrap fallback: loaded=%t calls=%v", ctl.isLoaded(), ctl.history())
			}
		})
	}
}

func TestLaunchdRecoverCompletesPastCallerDeadline(t *testing.T) {
	t.Parallel()
	ctl := &fakeLaunchctl{}
	h := testLaunchdHost(t, ctl)
	s := installLaunchdDaemon(t, h)
	callerCtx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ctl.mu.Lock()
	ctl.calls = nil
	ctl.bootoutPolls = 3
	// Cancel the caller's context as soon as bootout is sent, modeling a short
	// caller deadline (such as doctor's 2s timeout) expiring mid-teardown.
	ctl.onBootout = cancel
	ctl.mu.Unlock()

	now := time.Date(2026, 12, 25, 17, 30, 0, 0, time.UTC)
	pending, err := s.RecoverVersion(callerCtx, service.RefreshRequest{DaemonVersion: "0.1.3", BinaryVersion: "0.1.5", Running: true}, now)
	if err != nil || !pending || !ctl.isLoaded() {
		t.Fatalf("recovery interrupted by caller deadline after bootout: pending=%t loaded=%t err=%v calls=%v", pending, ctl.isLoaded(), err, ctl.history())
	}
	assertNoPendingMarker(t, h)
}
