//go:build windows

package windows

import (
	"context"

	"github.com/TomaszJanusz/kitbag/internal/platform"
)

// ServiceLayout is not implemented on Windows yet.
func (*Host) ServiceLayout() (platform.ServiceLayout, error) {
	return platform.ServiceLayout{}, unsupported("ServiceLayout")
}

// ServiceBinaryMatches is not implemented on Windows yet.
func (*Host) ServiceBinaryMatches(string, string) (bool, error) {
	return false, unsupported("ServiceBinaryMatches")
}

// ServiceControl is not implemented on Windows yet.
func (*Host) ServiceControl(context.Context, string, bool) error {
	return unsupported("ServiceControl")
}

// ServiceInspect is not implemented on Windows yet.
func (*Host) ServiceInspect(context.Context, bool) (platform.ServiceStatus, error) {
	return platform.ServiceStatus{}, unsupported("ServiceInspect")
}

// ServiceLinger is not implemented on Windows yet.
func (*Host) ServiceLinger(context.Context) (bool, error) { return false, unsupported("ServiceLinger") }

// UnitInspect is not implemented on Windows yet.
func (*Host) UnitInspect(context.Context, string) (platform.UnitStatus, error) {
	return platform.UnitStatus{}, unsupported("UnitInspect")
}
