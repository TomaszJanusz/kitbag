package releasesig

import (
	"os"
	"strings"
	"testing"

	"github.com/sigstore/sigstore-go/pkg/bundle"
	"github.com/sigstore/sigstore-go/pkg/fulcio/certificate"
	"github.com/sigstore/sigstore-go/pkg/verify"
)

func publishedRelease(t *testing.T) (checksums, bundleJSON []byte) {
	t.Helper()
	checksums, err := os.ReadFile("testdata/checksums.txt")
	if err != nil {
		t.Fatal(err)
	}
	bundleJSON, err = os.ReadFile("testdata/checksums.txt.sigstore.json")
	if err != nil {
		t.Fatal(err)
	}
	return checksums, bundleJSON
}

func TestPublishedRelease(t *testing.T) {
	t.Parallel()
	checksums, bundleJSON := publishedRelease(t)
	if err := Verify(checksums, bundleJSON, "stable", "0.1.3"); err != nil {
		t.Fatal(err)
	}
	if err := Verify(append(checksums, '\n'), bundleJSON, "stable", "0.1.3"); err == nil {
		t.Fatal("accepted altered checksums")
	}
	if err := Verify(checksums, bundleJSON, "nightly", "0.1.4-nightly.1"); err == nil {
		t.Fatal("accepted a stable release caller for nightly")
	}
}

func TestRejectTamperedBundle(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		mutate func(*bundle.Bundle)
		name   string
	}{
		{name: "signature", mutate: func(b *bundle.Bundle) { b.GetMessageSignature().Signature[0] ^= 1 }},
		{name: "missing logs", mutate: func(b *bundle.Bundle) { b.GetVerificationMaterial().TlogEntries = nil }},
		{name: "missing proof", mutate: func(b *bundle.Bundle) {
			b.GetVerificationMaterial().GetTlogEntries()[0].InclusionProof = nil
		}},
		{name: "bad checkpoint", mutate: func(b *bundle.Bundle) {
			b.GetVerificationMaterial().GetTlogEntries()[0].GetInclusionProof().GetCheckpoint().Envelope = "changed"
		}},
		{name: "missing timestamps", mutate: func(b *bundle.Bundle) {
			material := b.GetVerificationMaterial()
			material.TimestampVerificationData = nil
			material.GetTlogEntries()[0].InclusionPromise = nil
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checksums, bundleJSON := publishedRelease(t)
			var signed bundle.Bundle
			if err := signed.UnmarshalJSON(bundleJSON); err != nil {
				t.Fatal(err)
			}
			tc.mutate(&signed)
			data, err := signed.MarshalJSON()
			if err != nil {
				t.Fatal(err)
			}
			if err = Verify(checksums, data, "stable", "0.1.3"); err == nil {
				t.Fatal("accepted altered bundle")
			}
		})
	}
}

func TestRejectWrongCertificateIdentity(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		mutate func(*verify.CertificateIdentity)
		name   string
	}{
		{name: "issuer", mutate: func(id *verify.CertificateIdentity) { id.Issuer.Issuer = "https://accounts.google.com" }},
		{name: "workflow", mutate: func(id *verify.CertificateIdentity) {
			id.SubjectAlternativeName.SubjectAlternativeName = workflowBase + "other.yml" + mainRef
		}},
		{name: "repository ID", mutate: func(id *verify.CertificateIdentity) { id.SourceRepositoryIdentifier = "1234" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checksums, bundleJSON := publishedRelease(t)
			id := workflowIdentity(mainRef, workflowBase+"release-please.yml"+mainRef)
			tc.mutate(&id)
			if err := verifyBundle(checksums, bundleJSON, verify.CertificateIdentities{id}); err == nil {
				t.Fatal("accepted certificate that did not match the policy")
			}
		})
	}
}

func TestRejectMixedLogProofs(t *testing.T) {
	t.Parallel()
	checksums, bundleJSON := publishedRelease(t)
	var signed, duplicate bundle.Bundle
	for _, target := range []*bundle.Bundle{&signed, &duplicate} {
		if err := target.UnmarshalJSON(bundleJSON); err != nil {
			t.Fatal(err)
		}
	}
	entry := duplicate.GetVerificationMaterial().GetTlogEntries()[0]
	entry.InclusionProof = nil
	material := signed.GetVerificationMaterial()
	material.TlogEntries = append(material.TlogEntries, entry)
	data, err := signed.MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}
	// Retain a valid proof so parsing succeeds and the per-entry guard runs.
	var parsed bundle.Bundle
	if err = parsed.UnmarshalJSON(data); err != nil {
		t.Fatalf("mixed bundle rejected before the production guard: %v", err)
	}
	err = Verify(checksums, data, "stable", "0.1.3")
	if err == nil || !strings.Contains(err.Error(), "log entry is missing its inclusion proof") {
		t.Fatalf("expected the per-entry proof guard, got %v", err)
	}
}

func TestProductionRepositoryPolicy(t *testing.T) {
	t.Parallel()
	identities, err := releaseIdentities("stable", "0.1.3")
	if err != nil {
		t.Fatal(err)
	}
	// Claims are specified independently of the production policy constants.
	claims := certificate.Summary{
		SubjectAlternativeName: "https://github.com/TomaszJanusz/kitbag/.github/workflows/release.yml@refs/heads/main",
		Extensions: certificate.Extensions{
			Issuer:                     "https://token.actions.githubusercontent.com",
			BuildConfigURI:             "https://github.com/TomaszJanusz/kitbag/.github/workflows/release-please.yml@refs/heads/main",
			SourceRepositoryIdentifier: "1432346053",
		},
	}
	if _, err = identities.Verify(claims); err != nil {
		t.Fatalf("rejected the expected repository: %v", err)
	}
	claims.SourceRepositoryIdentifier = "1234"
	if _, err = identities.Verify(claims); err == nil {
		t.Fatal("production policy accepted another repository ID")
	}
}

func TestWorkflowChannelPolicy(t *testing.T) {
	t.Parallel()
	const tagRef = "@refs/tags/v0.1.3"
	for _, tc := range []struct {
		name, ref, caller, channel, version string
		ok                                  bool
	}{
		{"matching tag", tagRef, "release.yml" + tagRef, "stable", "0.1.3", true},
		{"wrong tag", tagRef, "release.yml" + tagRef, "stable", "0.1.4", false},
		{"tag in nightly", tagRef, "release.yml" + tagRef, "nightly", "0.1.4-nightly.1", false},
		{"nightly", mainRef, "release-nightly.yml" + mainRef, "nightly", "0.1.4-nightly.1", true},
		{"nightly in stable", mainRef, "release-nightly.yml" + mainRef, "stable", "0.1.3", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			identities, err := releaseIdentities(tc.channel, tc.version)
			if err != nil {
				t.Fatal(err)
			}
			_, err = identities.Verify(certificate.Summary{
				SubjectAlternativeName: releaseWorkflow + tc.ref,
				Extensions: certificate.Extensions{
					Issuer: issuer, BuildConfigURI: workflowBase + tc.caller, SourceRepositoryIdentifier: repositoryID,
				},
			})
			if (err == nil) != tc.ok {
				t.Fatalf("identity check: %v", err)
			}
		})
	}
}
