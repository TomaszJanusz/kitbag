# Minimum versions and verified updates

`min_tool_version` is a semantic version. A local manifest requiring a newer
KitBag blocks sync, plan, status, adopt, unmanage, revert (including `--list`),
and doctor with exit 4 before creating state directories, taking locks,
recovering a journal, fetching, moving targets or saving state. A manifest
`schema` newer than the running KitBag reads is blocked the same way. Both keys
are read before the rest of the manifest is validated, so unknown keys from a
newer schema never hide the requirement; an unmet minimum is reported first. Doctor also
suppresses `--report` writes on this failure. Development builds compare as
`0.0.0-dev`. Revert remains available with a missing or damaged manifest, but
cannot bypass a readable manifest's minimum version.

Status prints `tool too old`, the required version and the running version
(for a newer schema: the manifest schema, the running version and the schema it
reads); the text is red when colour is enabled and honours `NO_COLOR`. Status
JSON adds `tool_too_old` with `type: "tool-too-old"`, `current`, `repository`,
and either `required` (unmet minimum) or `schema` and `supported_schema`
(newer schema). Core workflow and doctor accept an optional `Emit` callback for
the same typed `compatibility.Event`. This transient event can feed a tray or
API without changing the host. There is no event file or API dependency.

The local check runs before any writes. If the minimum first arrives through
a clone or pull, the newly acquired manifest is checked again before recovery
or apply. That source acquisition has necessarily changed Git's working copy
and metadata; sync retains its existing explicit last-sync failure record
(exit 4, zero applied changes). Existing target/state contents are never
recovered or applied from that incompatible tree. A manifest already known to
be incompatible does not even update the last-sync record. The testscripts
`min_tool_version.txtar` and `manifest_schema.txtar` compare complete HOME tree
snapshots, including contents, modes, links and file modification times, with
both absent and existing state. `sync.txtar` covers a minimum introduced by a pull.

## Install-source stamp

Installers write a regular UTF-8 file named `kitbag.install-source` next to
the actual executable, with exactly one source value and an optional trailing
newline:

```text
homebrew
```

Values: `homebrew`, `deb`, `rpm`, `aur`, `install-script`, `release-archive`,
`go-install`. A missing or unrecognized stamp means `unknown`; an unreadable
stamp is an error. Stamp reading uses `platform.FS`. Executable discovery
resolves installer symlinks before selecting the sibling stamp. Writers: release
archives ship `release-archive`, `install.sh` writes `install-script`, deb/rpm
and AUR packages install theirs beside `/usr/lib/kitbag/kitbag`, and the
Homebrew formula writes `homebrew` beside `libexec/kitbag`
([install.md](install.md)).
Never add a direct-install stamp to a package-owned executable to bypass its
package manager.

`kitbag self-update` prints the owning tool's command and does no network or
filesystem writes for package sources:

| Source | Guidance |
| --- | --- |
| homebrew | `brew upgrade kitbag` |
| deb | `sudo apt-get update && sudo apt-get install --only-upgrade kitbag` |
| rpm | `sudo dnf upgrade kitbag` |
| aur | Use the AUR helper, for example `yay -Syu kitbag` |
| go-install | `go install github.com/TomaszJanusz/kitbag/cmd/kitbag@latest` |
| unknown | Reinstall through the original installer |

## Direct installation protocol

Only `install-script` and `release-archive` permit replacement. `--check` and
`--dry-run` verify the entire available release without writing or executing
it. `self-update` works without machine configuration or Git. It never requests
privilege escalation; an unwritable binary directory fails normally.

The default base URL is
`https://github.com/TomaszJanusz/kitbag/releases`.
`KITBAG_RELEASE_BASE_URL` selects a mirror or local test server, without
changing signature trust. HTTPS is required except for loopback HTTP. Redirects
follow the same rule. Requests have a two-minute timeout, context cancellation,
a ten-redirect limit and response size limits.

`--channel stable` (default) discovers a version through
`<base>/latest/download/kitbag-update.json`, then fetches its checksums, bundle
and archive from `<base>/download/v<version>/`. The mutable latest alias is used
only for discovery. `--channel nightly` uses `<base>/download/nightly/` for all
assets. Metadata contains the version and channel.

```json
{"version":"1.2.3","channel":"stable"}
```

Stable requires a plain `MAJOR.MINOR.PATCH` version. Nightly requires a
`nightly.` prerelease such as `1.3.0-nightly.20261025`. The updater authenticates
the exact discovery JSON bytes against the signed manifest before fetching the
archive. This binds the channel and version even when the signer ran from
`main` and catches metadata and asset mismatches during nightly publication.

- `checksums.txt.sigstore.json` is the Sigstore bundle for the exact bytes
  of `checksums.txt`. The manifest and bundle are each limited to 1 MiB.
- `checksums.txt` must contain one valid SHA-256 line each for the discovery JSON
  (limited to 16 KiB) and the selected archive.
- `kitbag_<version>_<GOOS>_<GOARCH>.tar.gz` must match its hash and contain one
  regular root entry `kitbag`. Other entries are skipped. The archive is limited
  to 64 MiB and the expanded executable to 128 MiB.

An older advertised version is an error. Matching versions are verified without
replacement. A mirror can still replay a complete, newer signed release or
withhold an update. Neither the GitHub alias nor the bundled log checkpoint
proves which release is latest.

## Signature trust and release integration

The exactly pinned [sigstore-go verifier](https://github.com/sigstore/sigstore-go/blob/v1.4.1/docs/verification.md)
verifies the checksum signature, the Fulcio code-signing certificate chain,
at least one certificate transparency SCT and a trusted Rekor inclusion proof
with its signed checkpoint. At least one authenticated observer timestamp
(a Rekor signed entry timestamp or RFC 3161 timestamp) anchors verification
within the signing certificate's validity period.

The certificate must use issuer `https://token.actions.githubusercontent.com`
and GitHub repository ID `1432346053`. The subject and build configuration URI
must match the following workflow paths under
`https://github.com/TomaszJanusz/kitbag/.github/workflows/`.

| Channel | Certificate subject | Build configuration URI |
| --- | --- | --- |
| Stable via Release Please | `release.yml@refs/heads/main` | `release-please.yml@refs/heads/main` |
| Stable via tag | `release.yml@refs/tags/v<version>` | `release.yml@refs/tags/v<version>` |
| Nightly | `release.yml@refs/heads/main` | `release-nightly.yml@refs/heads/main` |

### Trust snapshot and rotation

The updater embeds the Sigstore Public Good `trusted_root.json` target with
Fulcio CAs and Rekor, certificate transparency and timestamp authority keys.
The snapshot was obtained on 2026-12-05 from the
[Public Good TUF repository](https://tuf-repo-cdn.sigstore.dev) via the pinned
sigstore-go client's default bootstrap root (version 16). Its SHA-256 is
`6494e21ea73fa7ee769f85f57d5a3e6a08725eae1e38c755fc3517c9e6bc0b66`.

For a reviewed refresh, use the pinned library's `tuf.DefaultOptions()` with
`WithDisableLocalCache()`, create a client with `tuf.New`, and retrieve the
verified bytes using `client.GetTarget("trusted_root.json")`. Review the
key and validity-period changes, retain the exact authenticated target bytes in
`internal/releasesig/trusted-root.json`, update the recorded date and digest,
and verify current and retained release fixtures before shipping. Follow the
[upstream TUF bootstrap](https://github.com/sigstore/sigstore-go/blob/v1.4.1/pkg/tuf/options.go)
when updating the client or its root.

After asset download, verification uses only the bundle and the embedded
snapshot. It performs no online trust refresh, revocation lookup or
transparency-log freshness check. Existing binaries keep their pinned trust
until upgraded. If rotated trust material prevents a binary from authenticating
a release, install a fresh KitBag through an independently verified distribution
path. A release mirror cannot supply replacement trust material. Depguard
confines the verifier to `internal/releasesig` and release HTTP to
`internal/releasehttp`.

## Replacement and recovery

Core policy injects HTTP, signature verification, version probing and re-exec.
It uses `platform.FS.WriteAtomic` to stage, chmod, fsync, rename over the running
Unix binary, and sync the parent directory. The live executable name is never
removed first. An update lock serializes writers; its reusable `.update.lock`
file remains next to the binary. Provenance and the currently installed executable version are rechecked under
that lock, so a concurrent newer installation cannot be downgraded.

The original is preserved as `<binary>.old` before replacement. The new binary
must successfully print exactly `kitbag <advertised version>` through
`version --bare` before `.old` is removed. `--bare` avoids loading local config
or invoking Git during confirmation. A failed confirmation rolls back with
another atomic replacement. If rollback fails, `.old` remains for manual
recovery; the error says so. A pre-existing `.old` causes refusal, preserving
interrupted-update evidence. After confirmation the process re-execs
`kitbag version`. A re-exec failure leaves the confirmed new binary installed
and returns an error. Windows runtime support remains deferred.

Tests use the published v0.1.3 checksum manifest and bundle to exercise the
production verification policy offline. Policy and replacement tests inject the
verifier and cover in-memory platform faults, a loopback release server and a
real temp-directory replacement of a copied test executable. Re-exec is
injected so tests never replace the test runner process.
