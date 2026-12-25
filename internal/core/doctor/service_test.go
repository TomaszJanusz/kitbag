package doctor

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/TomaszJanusz/kitbag/internal/core/service"
	"github.com/TomaszJanusz/kitbag/internal/platform"
)

func TestServiceHealth(t *testing.T) {
	t.Parallel()
	s, host := subject(t)
	check := find(t, s.Run(t.Context()), "service")
	if check.Status != Warn {
		t.Fatal(check)
	}
	supervisor := service.Service{Host: host}
	options, err := supervisor.Current("daemon", service.DefaultInterval)
	must(t, err)
	must(t, host.MkdirAll(filepath.Dir(options.Binary), 0o755))
	must(t, host.WriteAtomic(options.Binary, nil, 0o755))
	_, err = supervisor.Install(t.Context(), options, true)
	must(t, err)
	if check = find(t, s.Run(t.Context()), "service"); check.Status != Warn || check.Fix == "" {
		t.Fatal(check)
	}
	_, err = supervisor.Install(t.Context(), options, false)
	must(t, err)
	if check = find(t, s.Run(t.Context()), "service"); check.Status != OK {
		t.Fatal(check)
	}
	// A package upgrade removed the executable the definition still runs.
	must(t, host.Remove(options.Binary))
	if check = find(t, s.Run(t.Context()), "service"); check.Status != Warn || !strings.Contains(check.Message, options.Binary+" no longer exists") || !strings.Contains(check.Fix, "kitbag service refresh") {
		t.Fatal(check)
	}
	must(t, host.WriteAtomic(options.Binary, nil, 0o755))
	layout, err := host.ServiceLayout()
	must(t, err)
	must(t, host.WriteAtomic(filepath.Join(layout.Directory, platform.ServiceLabel+".service"), []byte("stale"), 0o644))
	if check = find(t, s.Run(t.Context()), "service"); check.Status != Warn {
		t.Fatal(check)
	}
}

// KitBag is the CLI, the TUI and the background service: a machine without
// the service warns and names the fix.
func TestMissingServiceWarns(t *testing.T) {
	t.Parallel()
	s, _ := subject(t)
	check := find(t, s.Run(t.Context()), "service")
	if check.Status != Warn || check.Fix != "run kitbag service install" || !strings.Contains(check.Message, "not installed") {
		t.Fatal(check)
	}
}

type failedServiceHost struct {
	platform.Host
	code int
}

// ServiceInspect simulates an active job whose last process exited with code.
func (h failedServiceHost) ServiceInspect(context.Context, bool) (platform.ServiceStatus, error) {
	code := h.code
	return platform.ServiceStatus{Loaded: true, Active: true, Enabled: true, ExitCode: &code}, nil
}

func TestFailedTimerWarns(t *testing.T) {
	t.Parallel()
	s, host := subject(t)
	supervisor := service.Service{Host: host}
	options, err := supervisor.Current("timer", service.DefaultInterval)
	must(t, err)
	_, err = supervisor.Install(t.Context(), options, false)
	must(t, err)
	s.Host = failedServiceHost{Host: host, code: 1}
	if check := find(t, s.Run(t.Context()), "service"); check.Status != Warn {
		t.Fatal(check)
	}
}

// launchd keeps the restart status as the last exit code while the daemon it
// restarted onto a replaced executable runs; that is healthy.
func TestDaemonRestartStatusIsHealthy(t *testing.T) {
	t.Parallel()
	s, host := subject(t)
	supervisor := service.Service{Host: host}
	options, err := supervisor.Current("daemon", service.DefaultInterval)
	must(t, err)
	must(t, host.MkdirAll(filepath.Dir(options.Binary), 0o755))
	must(t, host.WriteAtomic(options.Binary, nil, 0o755))
	_, err = supervisor.Install(t.Context(), options, false)
	must(t, err)
	s.Host = failedServiceHost{Host: host, code: service.RestartExitCode}
	check := find(t, s.Run(t.Context()), "service")
	if check.Status != OK || check.Fix != "" || !strings.Contains(check.Message, "exit_code=75 (restarted after its executable was replaced)") {
		t.Fatal(check)
	}
}

type silentDropStartHost struct{ platform.Host }

func (h silentDropStartHost) ServiceControl(ctx context.Context, op string, timer bool) error {
	if op == "start" {
		return nil
	}
	return h.Host.ServiceControl(ctx, op, timer)
}

type launchdFakeHost struct{ platform.Host }

func (h launchdFakeHost) ServiceLayout() (platform.ServiceLayout, error) {
	layout, err := h.Host.ServiceLayout()
	layout.Manager = "launchd"
	return layout, err
}

func TestDoctorServiceFixDistinguishesFailedRefreshFromStopped(t *testing.T) {
	t.Parallel()
	s, host := subject(t)
	s.Host = launchdFakeHost{host}
	supervisor := service.Service{Host: s.Host}
	options, err := supervisor.Current("daemon", service.DefaultInterval)
	must(t, err)
	must(t, host.MkdirAll(filepath.Dir(options.Binary), 0o755))
	must(t, host.WriteAtomic(options.Binary, []byte("binary"), 0o755))

	// Deliberately stopped (--no-start): refresh is a no-op, so fix must suggest install.
	_, err = supervisor.Install(t.Context(), options, true)
	must(t, err)
	check := find(t, s.Run(t.Context()), "service")
	if check.Status != Warn || !strings.Contains(check.Fix, "kitbag service install") {
		t.Fatalf("expected install fix for deliberately stopped service, got %+v", check)
	}

	// Start, then fail a kitbag-initiated restart: pending marker stays -> fix suggests refresh.
	_, err = supervisor.Install(t.Context(), options, false)
	must(t, err)
	broken := service.Service{Host: silentDropStartHost{s.Host}}
	if _, err = broken.Refresh(t.Context(), service.RefreshRequest{DaemonVersion: "0.1.3", BinaryVersion: "0.1.5", Running: true}); err == nil {
		t.Fatal("expected refresh failure")
	}
	check = find(t, s.Run(t.Context()), "service")
	if check.Status != Warn || !strings.Contains(check.Message, "loaded=false") || !strings.Contains(check.Message, "stale=true") || !strings.Contains(check.Fix, "kitbag service refresh") {
		t.Fatalf("expected refresh fix for failed restart, got %+v", check)
	}
}

type slowStopHost struct {
	platform.Host
	delay time.Duration
}

func (h slowStopHost) ServiceControl(ctx context.Context, op string, timer bool) error {
	if op == "stop" {
		timerWait := time.NewTimer(h.delay)
		defer timerWait.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timerWait.C:
		}
	}
	return h.Host.ServiceControl(ctx, op, timer)
}

func TestDoctorSlowLaunchdUnloadStillCompletesRecovery(t *testing.T) {
	t.Parallel()
	s, host := subject(t)
	s.Host = slowStopHost{Host: launchdFakeHost{host}, delay: Timeout + 100*time.Millisecond}
	s.Version = "0.1.5"
	s.DaemonVersion = func(context.Context) (string, bool, error) { return "0.1.3", true, nil }
	s.Now = func() time.Time { return time.Date(2026, 12, 25, 17, 30, 0, 0, time.UTC) }

	supervisor := service.Service{Host: launchdFakeHost{host}}
	options, err := supervisor.Current("daemon", service.DefaultInterval)
	must(t, err)
	must(t, host.MkdirAll(filepath.Dir(options.Binary), 0o755))
	must(t, host.WriteAtomic(options.Binary, []byte("binary"), 0o755))
	_, err = supervisor.Install(t.Context(), options, false)
	must(t, err)

	report := s.Run(t.Context())
	svcCheck := find(t, report, "service")
	verCheck := find(t, report, "daemon-version")
	if svcCheck.Status != OK || !strings.Contains(svcCheck.Message, "loaded=true") || strings.Contains(svcCheck.Message, "stale=true") {
		t.Fatalf("service check unhealthy after slow unload: %+v", svcCheck)
	}
	if verCheck.Status != OK || !strings.Contains(verCheck.Message, "restarting on the new version") {
		t.Fatalf("daemon-version check failed after slow unload: %+v", verCheck)
	}
}
