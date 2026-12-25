# Service upgrade investigation

The maintainer observed a version mismatch after a Homebrew upgrade from 0.1.2
to 0.1.3. This investigation distinguishes source evidence and fake-host checks
from launchd runtime evidence. No live Mac was available; the cause on that Mac
cannot be confirmed without its loaded job definition and logs.

## Evidence

- In [v0.1.2 daemon.go](https://github.com/TomaszJanusz/kitbag/blob/v0.1.2/cmd/kitbag/daemon.go),
  `daemonExecutableCheck` is one minute, and `watchExecutable` captures the
  service layout's binary path. In
  [v0.1.2 executable.go](https://github.com/TomaszJanusz/kitbag/blob/v0.1.2/internal/daemonhost/executable.go),
  `Replaced` needs two settled metadata observations and a different digest.
  Detection can therefore take roughly 60–120 seconds, plus active work and
  supervisor scheduling when the watched path remains usable. The supplied
  roughly 130-second Linux observation is consistent with that delay, but
  timing alone does not prove recovery: the
  [rehearsal script](../scripts/upgrade-rehearsal.sh) also uses 130 seconds as
  its observation window for cases expected not to self-heal. It was not rerun
  here. In
  [v0.1.2 service_linux.go](https://github.com/TomaszJanusz/kitbag/blob/v0.1.2/internal/platform/unix/service_linux.go)
  the binary remains versioned, whereas
  [v0.1.2 service_darwin.go](https://github.com/TomaszJanusz/kitbag/blob/v0.1.2/internal/platform/unix/service_darwin.go)
  already calls `stableExecutable`. Linux keg-cleanup behavior is therefore
  not evidence that the Mac takes the same path.
- [v0.1.2 generate.go](https://github.com/TomaszJanusz/kitbag/blob/v0.1.2/internal/core/service/generate.go)
  emits unconditional `KeepAlive=true`. Exit 75 is a nonzero restart signal,
  not a launchd-specific magic status. Apple's
  [launchd.plist source manual](https://github.com/apple-oss-distributions/launchd/blob/main/man/launchd.plist.5)
  describes unconditional KeepAlive, conditional SuccessfulExit, and a default
  ten-second spawn throttle. SuccessfulExit=true conditions restart on a zero
  exit, while false conditions it on failure; that dictionary is not emitted
  here. No custom ThrottleInterval is emitted. Throttle delays spawning; it
  does not permanently suppress restart. This is
  source-based reasoning, not verification on the maintainer's macOS release.
- [unix/service.go](../internal/platform/unix/service.go), `stableExecutable`,
  recognizes both `bin/kitbag` and `libexec/kitbag` in versioned Cellar kegs and
  selects an opt/bin link only when it currently resolves to the running
  executable. [homebrew-formula.sh](../scripts/homebrew-formula.sh) installs to
  libexec and creates the bin link. A stable service path follows link rotation;
  a legacy loaded definition naming the deleted old keg cannot relaunch it.
- [unix/fs.go](../internal/platform/unix/fs.go), `Stat`, follows symlinks.
  [daemonhost/executable.go](../internal/daemonhost/executable.go) uses that
  target's size, mtime and mode, then a content digest; it does not compare link
  text. The watcher keeps its startup path after the old keg is deleted.
  The new fake-filesystem regression rotates a stable link, deletes its old
  target, accepts an identical-content replacement without restart, and detects
  changed content. This proves the requested policy through the fake FS, not
  native launchd behavior. Unchanged size/mtime/mode can still conceal changed
  content from the identity optimization; this change does not claim otherwise.

## Changes

The new daemon checks identity every five seconds, retaining two observations
and digest comparison. This shortens future passive detection to roughly
5–10 seconds before active-work/supervisor delays. It does not change code
already running in a 0.1.2 daemon.

New installed status/doctor/TUI clients automatically use
[service.RecoverVersion](../internal/core/service/recovery.go), outside the
process being stopped. Recovery reuses Refresh's saved-input rewrite and
systemd reload/restart or launchd bootout/bootstrap sequence. It acts only on
its own saved config, enabled daemon mode, a usable executable matching the
saved installation, and a newer observed client version (or an older daemon
without version metadata). A separate executable copy cannot authorize repair.
Matching versions, older clients, stopped/disabled jobs and timers are excluded.
A loaded launchd job whose saved Cellar path is missing can also be repaired
through a verified stable link for the same Homebrew installation.

A durable marker and refresh lock limit attempts to one per binary version per
ten minutes, including failures. The pending notice lasts at most 150 seconds;
failed attempts and persistent mismatches expose diagnostics rather than a
permanent “upgrading” state. Authorization/protocol failures do not authorize
recovery. Normal upgrades require no user-side refresh command.

## Limits and validation

Core/fake-host tests prove policy guards, desired supervisor calls, rewriting
of a removed saved Cellar path, cooldown across new clients, the bounded notice,
and visible failures. Doctor, adapter and shared-model tests prove automatic
invocation and pending versus persistent presentation. TUI goldens cover both states.
Temporary mutations prove the new regressions detect broken guards.

Not verified here: native launchd restart, throttle and process-group behavior;
a live Homebrew upgrade on macOS; Linux systemd upgrade timing in this run;
Windows runtime. Existing Darwin source/stub tests and Linux tests do not prove
launchd runtime. A stale legacy job with no running new client cannot acquire
new repair code by itself; that migration case still needs a live Mac rehearsal
before claiming unattended recovery of every prior installation.

## macOS asynchronous bootout teardown (0.1.3 -> 0.1.5)

On a real Mac upgrading from 0.1.3 to 0.1.5 via Homebrew, `RecoverVersion`
triggered `refreshLaunchd`, which ran `launchctl bootout` and immediately called
`ServiceControl("start")`. Unified logs showed `launchctl bootout` returning
while launchd was still tearing down the old process (~24 ms later launchd
removed `dev.kitbag.agent`). During that window `ServiceInspect` still saw the
job as loaded, so `start` ran `launchctl kickstart` on the dying job instead of
`bootstrap`. `kickstart` exited 0, `refreshInstalled` cleared
`service-refresh-pending.json`, and `RecoverVersion` recorded no error, leaving
the LaunchAgent unloaded (`installed=true loaded=false active=false enabled=true
stale=false`) where follow-up `kitbag service refresh` treated it as up to date.

The fix addresses this in three places:

1. `unix.Host.ServiceControl("stop")` on macOS waits (bounded, polling
   `launchctl print`) until launchd reports exit 113 (unloaded) before
   returning, and fails if the job remains loaded past the bound.
2. `unix.Host.ServiceControl("start")` verifies the job is loaded after
   `kickstart` (falling back to `bootstrap` if an unload raced it) and after
   `bootstrap` (failing if still unloaded); `service.Service.refreshLaunchd`
   also verifies `ServiceInspect` reports `Loaded` before clearing
   `service-refresh-pending.json`.
3. When a kitbag-initiated restart fails, `service-refresh-pending.json` stays
   on disk (`stale=true`), `RecoverVersion` records and keeps surfacing the
   failure to `status`/`doctor` while pending, `doctor` points to
   `kitbag service refresh`, and `kitbag service refresh` bootstraps the job back.
   A service deliberately stopped or booted out by the user has no pending
   marker (`stale=false`): `kitbag service refresh` leaves it stopped and
   `doctor` points to `kitbag service install`.

The automated [upgrade rehearsal](release.md#upgrade-rehearsal) runs only on
Linux/systemd, so this macOS launchd path was not exercised by it. Fake
`launchctl` tests (unit, core, client `RecoverVersion` and detached refresh
helper subprocess) cover the delayed-unload race; a live Mac Homebrew upgrade
still requires maintainer QA.
