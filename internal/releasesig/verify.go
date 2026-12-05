// Package releasesig verifies Sigstore keyless signatures over release checksums.
package releasesig

import (
	"bytes"
	_ "embed"
	"errors"

	"github.com/sigstore/sigstore-go/pkg/bundle"
	"github.com/sigstore/sigstore-go/pkg/fulcio/certificate"
	"github.com/sigstore/sigstore-go/pkg/root"
	"github.com/sigstore/sigstore-go/pkg/verify"
)

const (
	issuer          = "https://token.actions.githubusercontent.com"
	workflowBase    = "https://github.com/TomaszJanusz/kitbag/.github/workflows/"
	mainRef         = "@refs/heads/main"
	releaseWorkflow = workflowBase + "release.yml"
	repositoryID    = "1432346053"
)

// The Sigstore Public Good TUF target is pinned at build time. See docs/self-update.md
// for its provenance and refresh procedure.
//
//go:embed trusted-root.json
var trustedRootJSON []byte

// Verify authenticates the exact checksum bytes for the selected channel and version.
func Verify(checksums, bundleJSON []byte, channel, version string) error {
	identities, err := releaseIdentities(channel, version)
	if err != nil {
		return err
	}
	return verifyBundle(checksums, bundleJSON, identities)
}

func verifyBundle(checksums, bundleJSON []byte, identities verify.CertificateIdentities) error {
	var signed bundle.Bundle
	if err := signed.UnmarshalJSON(bundleJSON); err != nil {
		return err
	}
	if signed.GetMessageSignature() == nil || !signed.HasInclusionProof() {
		return errors.New("release bundle requires a blob signature and transparency log inclusion proof")
	}
	// Require proofs on every entry so a trusted inclusion promise cannot
	// satisfy the log threshold alongside an unrelated, untrusted proof.
	for _, entry := range signed.GetVerificationMaterial().GetTlogEntries() {
		if entry.GetInclusionProof() == nil {
			return errors.New("release log entry is missing its inclusion proof")
		}
	}
	trusted, err := root.NewTrustedRootFromJSON(trustedRootJSON)
	if err != nil {
		return err
	}
	verifier, err := verify.NewVerifier(trusted,
		verify.WithTransparencyLog(1), verify.WithSignedCertificateTimestamps(1), verify.WithObserverTimestamps(1))
	if err != nil {
		return err
	}
	options := make([]verify.PolicyOption, 0, len(identities))
	for _, identity := range identities {
		options = append(options, verify.WithCertificateIdentity(identity))
	}
	_, err = verifier.Verify(&signed, verify.NewPolicy(verify.WithArtifact(bytes.NewReader(checksums)), options...))
	return err
}

func releaseIdentities(channel, version string) (verify.CertificateIdentities, error) {
	switch channel {
	case "stable":
		tagRef := "@refs/tags/v" + version
		return verify.CertificateIdentities{
			workflowIdentity(mainRef, workflowBase+"release-please.yml"+mainRef),
			workflowIdentity(tagRef, releaseWorkflow+tagRef),
		}, nil
	case "nightly":
		return verify.CertificateIdentities{workflowIdentity(mainRef, workflowBase+"release-nightly.yml"+mainRef)}, nil
	default:
		return nil, errors.New("unsupported release signature channel")
	}
}

func workflowIdentity(ref, caller string) verify.CertificateIdentity {
	return verify.CertificateIdentity{
		SubjectAlternativeName: verify.SubjectAlternativeNameMatcher{SubjectAlternativeName: releaseWorkflow + ref},
		Issuer:                 verify.IssuerMatcher{Issuer: issuer},
		Extensions: certificate.Extensions{
			BuildConfigURI:             caller,
			SourceRepositoryIdentifier: repositoryID,
		},
	}
}
