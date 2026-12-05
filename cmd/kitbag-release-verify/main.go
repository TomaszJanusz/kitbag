// Command kitbag-release-verify checks assets against the updater's production policy.
// It is used by the publishing gate and is not distributed with KitBag.
package main

import (
	"errors"
	"fmt"
	"os"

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
	const argumentCount = 2
	if len(args) != argumentCount {
		return errors.New("usage: kitbag-release-verify CHANNEL VERSION (from the repository root)")
	}
	checksums, err := os.ReadFile("dist/checksums.txt")
	if err != nil {
		return err
	}
	signature, err := os.ReadFile("dist/checksums.txt.sigstore.json")
	if err != nil {
		return err
	}
	return releasesig.Verify(checksums, signature, args[0], args[1])
}
