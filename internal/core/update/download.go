package update

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"path"
	"strings"

	"github.com/TomaszJanusz/kitbag/pkg/manifest"
)

// Limits bound both compressed downloads and expanded executables.
const (
	metadataLimit int64 = 16 << 10
	checksumLimit int64 = 1 << 20
	bundleLimit   int64 = 1 << 20
	archiveLimit  int64 = 64 << 20
	binaryLimit   int64 = 128 << 20

	metadataName = "kitbag-update.json"
	checksumName = "checksums.txt"
	bundleName   = "checksums.txt.sigstore.json"
)

type (
	artifact struct {
		version string
		binary  []byte
	}
	metadata struct {
		Version string `json:"version"`
		Channel string `json:"channel"`
	}
)

func (s Service) download(ctx context.Context, channel string) (artifact, error) {
	root := strings.TrimRight(s.BaseURL, "/")
	base := root + "/latest/download"
	if channel == "nightly" {
		base = root + "/download/nightly"
	}
	data, err := s.Fetch(ctx, base+"/"+metadataName, metadataLimit)
	if err != nil {
		return artifact{}, err
	}
	var meta metadata
	if err = json.Unmarshal(data, &meta); err != nil {
		return artifact{}, err
	}
	if err = validateRelease(meta, channel); err != nil {
		return artifact{}, err
	}
	// Latest is only a discovery alias. Fetch the stable payload by version
	// so a publication during an update cannot change the selected release.
	if channel == "stable" {
		base = root + "/download/v" + meta.Version
	}
	checksums, err := s.signedChecksums(ctx, base, meta)
	if err != nil {
		return artifact{}, err
	}
	if err = verifyChecksum(checksums, metadataName, data); err != nil {
		return artifact{}, err
	}
	return s.downloadArchive(ctx, base, meta.Version, checksums)
}

func (s Service) downloadArchive(ctx context.Context, base, version string, checksums []byte) (artifact, error) {
	name := fmt.Sprintf("kitbag_%s_%s_%s.tar.gz", version, s.OS, s.Arch)
	expected, err := checksum(checksums, name)
	if err != nil {
		return artifact{}, err
	}
	archive, err := s.Fetch(ctx, base+"/"+name, archiveLimit)
	if err != nil {
		return artifact{}, err
	}
	if !matchesChecksum(archive, expected) {
		return artifact{}, fmt.Errorf("checksum mismatch for %s", name)
	}
	binary, err := unpack(archive)
	return artifact{version: version, binary: binary}, err
}

func validateRelease(meta metadata, channel string) error {
	// CheckVersion validates the current version even without a minimum.
	if err := (&manifest.Manifest{}).CheckVersion(meta.Version); err != nil {
		return err
	}
	version, _, hasBuild := strings.Cut(meta.Version, "+")
	if hasBuild {
		return fmt.Errorf("release version includes build metadata: %w", fs.ErrInvalid)
	}
	_, prerelease, _ := strings.Cut(version, "-")
	if meta.Channel != channel || channel == "stable" && prerelease != "" || channel == "nightly" && !strings.HasPrefix(prerelease, "nightly.") {
		return fmt.Errorf("release does not match requested channel %s: %w", channel, fs.ErrInvalid)
	}
	return nil
}

func checksum(data []byte, name string) (string, error) {
	var found string
	for line := range strings.SplitSeq(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 || strings.TrimPrefix(fields[1], "*") != path.Base(name) {
			continue
		}
		decoded, err := hex.DecodeString(fields[0])
		if err != nil || len(decoded) != sha256.Size || found != "" {
			return "", fmt.Errorf("invalid or duplicate checksum for %s", name)
		}
		found = strings.ToLower(fields[0])
	}
	if found == "" {
		return "", fmt.Errorf("%s missing from signed checksums", name)
	}
	return found, nil
}

func verifyChecksum(checksums []byte, name string, data []byte) error {
	expected, err := checksum(checksums, name)
	if err != nil {
		return err
	}
	if !matchesChecksum(data, expected) {
		return fmt.Errorf("checksum mismatch for %s", name)
	}
	return nil
}

func matchesChecksum(data []byte, expected string) bool {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]) == expected
}

func (s Service) signedChecksums(ctx context.Context, base string, meta metadata) ([]byte, error) {
	data, err := s.Fetch(ctx, base+"/"+checksumName, checksumLimit)
	if err != nil {
		return nil, err
	}
	bundle, err := s.Fetch(ctx, base+"/"+bundleName, bundleLimit)
	if err != nil {
		return nil, err
	}
	if err = s.Verify(data, bundle, meta.Channel, meta.Version); err != nil {
		return nil, fmt.Errorf("release signature: %w", err)
	}
	return data, nil
}
