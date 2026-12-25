package apply

import (
	"path/filepath"
	"strings"

	"github.com/TomaszJanusz/kitbag/internal/core/plan"
	"github.com/TomaszJanusz/kitbag/internal/core/state"
)

func validateStorage(session *state.Session, p plan.Plan) (string, error) {
	logical, err := session.Directory()
	if err != nil {
		return "", err
	}
	resolved, err := session.ResolvedDirectory()
	if err != nil {
		return "", err
	}
	for _, op := range p.Operations {
		if overlapsDir(logical, op.Path) || overlapsDir(resolved, op.Path) {
			return "", errUsage()
		}
	}
	return resolved, nil
}

func overlapsDir(dir, path string) bool {
	return contains(dir, path) || contains(path, dir)
}

func contains(parent, path string) bool {
	for {
		if strings.EqualFold(parent, path) {
			return true
		}
		next := filepath.Dir(path)
		if next == path {
			return false
		}
		path = next
	}
}
