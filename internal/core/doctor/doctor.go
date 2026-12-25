// Package doctor diagnoses synchronization prerequisites through injected contracts.
package doctor

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/TomaszJanusz/kitbag/internal/config"
	"github.com/TomaszJanusz/kitbag/internal/core/apply"
	"github.com/TomaszJanusz/kitbag/internal/core/compatibility"
	"github.com/TomaszJanusz/kitbag/internal/core/discover"
	"github.com/TomaszJanusz/kitbag/internal/core/state"
	"github.com/TomaszJanusz/kitbag/internal/platform"
	"github.com/TomaszJanusz/kitbag/internal/vcs"
)

// Status is the stable diagnostic severity.
type Status string

// Diagnostic severities. Skipped checks are OK with an explicit skipped message.
const (
	OK   Status = "OK"
	Warn Status = "WARN"
	Fail Status = "FAIL"
)

// Check is one result. Non-OK results always have a one-line fix.
type Check struct {
	ID      string `json:"id"`
	Status  Status `json:"status"`
	Message string `json:"message"`
	Fix     string `json:"fix"`
}

// Report is a versioned, deterministic list in registry order.
type Report struct {
	ToolTooOld   *compatibility.Event `json:"-"`
	Checks       []Check              `json:"checks"`
	DoctorSchema int                  `json:"doctor_schema"`
}

// Service supplies all host, state and process dependencies. Open and VersionProbe
// accept contexts and must respect cancellation. Offline disables remote probes.
// Homes resolves the default directory of a target that lists no instances.
type Service struct {
	DaemonVersion                           func(context.Context) (string, bool, error)
	Now                                     func() time.Time
	Emit                                    func(compatibility.Event)
	Host                                    platform.Host
	Homes                                   discover.Table
	Store                                   *state.Store
	Open                                    func(context.Context) (vcs.Backend, vcs.Resolution, error)
	VersionProbe                            func(context.Context, string) (string, error)
	Repository, Version, HostFlag, ModeFlag string
	ServiceConfig                           string
	Config                                  config.Config
	Offline                                 bool
}

// Timeout bounds each network/process operation independently.
const Timeout = 2 * time.Second

// Run rejects an unmet minimum version before probes; otherwise it executes
// the registry serially and continues after failed prerequisites.
func (s Service) Run(ctx context.Context) Report {
	r := Report{DoctorSchema: 1, Checks: []Check{}}
	if err := compatibility.Check(s.Host, s.Repository, s.Version, s.Emit); err != nil {
		r.ToolTooOld = compatibility.FromError(err, s.Repository)
		r.Checks = []Check{tooOld(r.ToolTooOld, s.Version, err)}
		return r
	}
	for _, check := range []func(context.Context) []Check{s.manifestChecks, s.gitChecks, s.sshChecks, s.agentChecks, s.stateChecks, s.backupChecks, s.serviceChecks, s.legacyChecks} {
		r.Checks = append(r.Checks, check(ctx)...)
	}
	for i := range r.Checks {
		r.Checks[i].Message = strings.Join(strings.Fields(r.Checks[i].Message), " ")
	}
	return r
}

// tooOld is the only check reported for a manifest written for a newer tool.
func tooOld(event *compatibility.Event, version string, err error) Check {
	if event.Schema != 0 {
		return result("manifest-schema", fmt.Sprintf("manifest schema %d; kitbag %s reads schema %d", event.Schema, version, event.SupportedSchema), "upgrade kitbag to a release that reads this manifest schema", err, Fail)
	}
	return result("tool-version", "kitbag "+version+"; min_tool_version "+event.Required, "upgrade kitbag to the manifest's min_tool_version", err, Fail)
}

// Code follows the shared CLI table: a manifest needing a newer tool
// (min_tool_version or schema) is 4, other FAIL results (or WARN under strict)
// are 1. Ordinary warnings exit successfully.
func (r Report) Code(strict bool) apply.Code {
	code := apply.OK
	for _, check := range r.Checks {
		if check.Status == Fail || strict && check.Status == Warn {
			code = max(code, apply.Warnings)
		}
		if (check.ID == "tool-version" || check.ID == "manifest-schema") && check.Status == Fail {
			code = apply.ToolTooOld
		}
	}
	return code
}

func result(id, message, fix string, err error, severity Status) Check {
	if err == nil {
		return Check{ID: id, Status: OK, Message: message}
	}
	return Check{ID: id, Status: severity, Message: message + ": " + err.Error(), Fix: fix}
}
