// Command kitbag-release-verify checks assets against the updater's production policy.
// It is used by the publishing gate and is not distributed with KitBag.
package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/TomaszJanusz/kitbag/internal/releasesig"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		if _, writeErr := fmt.Fprintln(os.Stderr, err); writeErr != nil {
			os.Exit(1)
		}
		os.Exit(1)
	}
}

func run(args []string) error {
	const argumentCount = 4
	if len(args) != argumentCount {
		return errors.New("usage: verify CHANNEL VERSION CHECKSUMS BUNDLE")
	}
	checksums, err := os.ReadFile(filepath.Clean(args[2]))
	if err != nil {
		return err
	}
	signature, err := os.ReadFile(filepath.Clean(args[3]))
	if err != nil {
		return err
	}
	return releasesig.Verify(checksums, signature, args[0], args[1])
}
