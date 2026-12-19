# Stable release verification

Stable distributions use keyless signatures from the approved GitHub Actions
workflow. RC5 archives predate this signing contract. A dispatch build remains
a development candidate. The owner selects the exact successful Stable tag
build, revision, run ID and attempt. The following instructions apply to the
signed Stable distribution produced by those workflows.

The repository and GHCR packages may remain private. Fulcio and Rekor are
public services. The release identity, source repository, Git ref, commit,
invocation, certificate, digest, signing time and attestation metadata may be
publicly visible. Production credentials and private diagnostic logs are
excluded from the signing payload. No GitHub Enterprise Cloud attestation
entitlement is required by this workflow.

## Build provenance v1

The release payload is the successful output of the candidate job from the
exact tag build. Before the owner creates the v1.0.1 tag, require successful
main CI and run the Dependency vulnerability audit workflow manually on the
approved source SHA. Wait for both security gates to succeed. Run the build-only
`release.yml` dispatch on the same SHA with `version=v1.0.1` and review its
reproducibility, packaging, security and deployment evidence. Require the
`Verify exported release archives` step to succeed. It validates the actual
App and deployment-db image graphs, runtime metadata, SBOMs, binary archive,
installation kit and Compose using the same verifier as the tagged payload.
That dispatch produces diagnostics without Stable signatures. The signing
job requires that standalone audit, the candidate's own runtime/test/deployment-db
gates and the exported archive verification. The separate signing job checks the producer job and required
gates via the GitHub API and verifies the downloaded artifact ID and transport
digest. It uses short-lived GitHub Actions OIDC credentials to sign
`SHA256SUMS` and an in-toto SLSA v1 predicate over that same manifest.
The predicate identifies source, workflow, invocation, producer job,
artifact ID, toolchain, dependency locks, security evidence, standalone audit run/attempt and passed CI gates.
This format makes a CI-authenticated assertion about the actual build.
It carries no claim of achieving a particular SLSA Build level.

Every required payload file has an exact checksum, including binary,
binary/installation/image archives, Compose, four CycloneDX SBOMs and release
metadata. The producer's diagnostic artifact can include failures and is
never a release payload. Keep both signed bundles with the payload.
Do not regenerate SHA256SUMS after signing.

The original v1.0.0 tag remains at its original commit. Its tagged workflow
failed at archive verification and no GitHub Release was published for it.
Use the new v1.0.1 tag only after the approved build-only archive gate passes
on the exact new release commit.

## Independent build verification

Before creating the new tag, obtain the build-only diagnostics from the
successful dispatch. From the clean checkout of its approved commit, verify
the downloaded `dist` tree and the actual archives again. Set `candidate_run`
and `candidate_attempt` to the verified dispatch identity.

```bash
set -euo pipefail
version=v1.0.1
: "${approved_sha:?set approved full Stable SHA}"
: "${candidate_run:?set exact build-only run ID}"
: "${candidate_attempt:?set exact build-only run attempt}"
: "${trusted_source:?set absolute path of trusted clean checkout}"
: "${candidate_dist:?set absolute path of downloaded diagnostics dist}"
(cd "$candidate_dist" && sha256sum --strict -c SHA256SUMS)
python3 "$trusted_source/scripts/ci/release_trust.py" verify-candidate \
  --directory "$candidate_dist" --version "$version" --revision "$approved_sha" \
  --run-id "$candidate_run" --run-attempt "$candidate_attempt"
```

Both the workflow and local `verify-candidate` command are read-only archive
checks. Signing and publication require the later successful tag build.

The current CI produces separate release-diagnostics, release-payload and
release-signed artifacts. Select release-signed-RUN-ATTEMPT only after
verify-signatures succeeds. Treat release-final-RUN-ATTEMPT from the
successful finalization workflow as the complete deliverable.

Obtain the complete flat signed payload and separately establish the trusted
release commit, tag and producer run/attempt through the owner's approved
release record. Obtain a clean checkout of that exact source revision through
a trusted channel. Run the verifier from that source before executing tools
or scripts from the downloaded distribution. For example, in Bash:

```bash
set -euo pipefail
version=v1.0.1
: "${approved_sha:?set approved full Stable SHA}"
: "${approved_run:?set approved producer run ID}"
: "${approved_attempt:?set approved producer run attempt}"
: "${trusted_source:?set absolute path of trusted clean checkout}"
: "${delivery:?set absolute path of downloaded signed release payload}"
test "$(git -C "$trusted_source" rev-parse HEAD)" = "$approved_sha"
test "$(git -C "$trusted_source" rev-parse "refs/tags/$version^{commit}")" = "$approved_sha"
cosign="$(python3 "$trusted_source/scripts/ci/tools.py" cosign)"
(
  cd "$delivery"
  identity="https://github.com/yaretsuo/gocloudengine/.github/workflows/release.yml@refs/tags/$version"
  policy=(--certificate-identity "$identity"
          --certificate-oidc-issuer https://token.actions.githubusercontent.com
          --rekor-threshold=1)
  "$cosign" verify-blob "${policy[@]}" --bundle SHA256SUMS.sigstore.json SHA256SUMS
  "$cosign" verify-blob-attestation "${policy[@]}" --check-claims=true \
    --type https://slsa.dev/provenance/v1 \
    --bundle SHA256SUMS.provenance.sigstore.json SHA256SUMS
)
python3 "$trusted_source/scripts/ci/release_trust.py" verify-build \
  --directory "$delivery" --version "$version" --revision "$approved_sha" \
  --run-id "$approved_run" --run-attempt "$approved_attempt"
(cd "$delivery" && sha256sum --strict -c SHA256SUMS)
```

For a complete final delivery containing both OCI mapping files, use
`verify-offline` with the same arguments in place of `verify-build`.
It verifies both signatures, provenance and archive identity; live registry
retrieval is performed separately by `verify-release`.

The Python verifier is mandatory for this procedure. Cosign verifies signature,
SAN identity, issuer, trusted timestamp and transparency log evidence. The
verifier also checks the modern Fulcio certificate extensions for workflow,
source revision, ref, private repository, event, hosted runner and actual run
invocation. It validates the verified provenance subject and predicate,
manifest completeness, safe names, checksums, image archive graph,
runtime metadata, SBOM and installation archive consistency. Choose the
expected release from a trusted source rather than relying on the values
supplied by the download. The Stable policy excludes the OIDC smoke workflow
and dispatch builds.

The verifier uses the pinned Cosign and ORAS assets in tools.lock.json and
Sigstore's public-good TUF trust information. An initial verification needs
those tools and trusted root metadata available. For installations without
network connectivity, complete cryptographic verification on a trusted
connected verifier before transferring the verified unchanged kit and image
archives to the offline destination. Recheck their hashes there against the
already verified manifest. The offline deployment itself uses the two local
images and does not need these release tools. Store both bundles and the
manifest alongside the archived verified files.

## Online installation Compose

For registry-based installation, run the complete verification on a trusted
connected machine using the approved release record and source checkout
described above. The existing verification still requires the complete signed
payload, including the archives, and retrieves the published OCI graphs from
the registry. It checks all signatures, provenance, SHA-256 checksums, image
archive identity and the signed OCI mapping.

The release pipeline appends the exact digest-pinned Compose bytes to the
approved release notes. A verifier supporting `--compose-output` can export
those same bytes directly after successful published-registry verification.
Choose a new file outside the signed payload directory:

```bash
: "${online_compose:?set absolute path for a new compose.yaml outside delivery}"
python3 "$trusted_source/scripts/ci/release_trust.py" verify-release \
  --directory "$delivery" --version "$version" --revision "$approved_sha" \
  --run-id "$approved_run" --run-attempt "$approved_attempt" --phase published \
  --compose-output "$online_compose"
```

The reported `sha256:` digest identifies the verified Stack Compose layer.
Transfer the exported Compose and the independently established digest to the
installation host over a trusted channel, or compare the Compose copied from
the release notes against that digest before running it. Keep the final LF
when copying the YAML. The export can be used if the copied bytes differ.
The installation host can then pull the two digest-pinned images directly
through Docker Compose. The source checkout, TAR archives and verification
tools stay on the trusted verifier. If there is no separate trusted verifier,
perform the complete verification locally before installation.

The signed standalone `compose.yaml` in the build payload remains identical
to the file in the installation kit and uses versioned image tags for offline
image loading. The online Compose is the deterministic, digest-pinned form
of those bytes, authenticated by the signed OCI mapping. See the
[installation guide](DOCKER_DEPLOYMENT.md#online-installation).

## Staging and registry proof

Only the owner performs registry writes. The payload must come from the
successful tag build and independent signature verification job. Authentication
to private GHCR uses the existing authorized Docker/ORAS client context.
Ensure serialized publishing and use an isolated Docker store or unused
local release tags. The commands below are intended for an approved future
release.

The first command verifies build provenance, all payload checksums and the
actual successful producer run before loading images and writing the
temporary stage-RUN-ATTEMPT tags. It refuses to overwrite a final version or
staging tag. It publishes only a temporary OCI 1.1 Stack generated from
the signed Compose with both version references explicitly digest-pinned.
No environment file or credentials are embedded into the Stack.
The temporary package versions are accessible to authorized package readers.

```bash
python3 "$trusted_source/scripts/ci/release_trust.py" stage \
  --directory "$delivery" --version "$version" --revision "$approved_sha" \
  --run-id "$approved_run" --run-attempt "$approved_attempt" \
  --confirm "$version@$approved_sha"
```

Record the three actual staging manifest digests printed by the command.
With the owner's approval, run the manual workflow **Release OCI verification**
on the exact approved Stable tag. It requires the signed artifact ID from the
successful tag workflow and the three expected staging digests.

```bash
: "${signed_artifact_id:?set exact release-signed artifact ID}"
: "${app_digest:?set staged app manifest digest}"
: "${db_digest:?set staged database manifest digest}"
: "${stack_digest:?set staged stack manifest digest}"
gh workflow run release-finalize.yml --repo yaretsuo/gocloudengine --ref "$version" \
  -f revision="$approved_sha" -f producer-run="$approved_run" \
  -f producer-attempt="$approved_attempt" -f signed-artifact="$signed_artifact_id" \
  -f app-digest="$app_digest" -f db-digest="$db_digest" -f stack-digest="$stack_digest"
```

The workflow has read-only GHCR permissions. The signing job receives no
registry-write permission. It downloads the exact signed artifact and
independently retrieves the manifest, config and layers by digest.
It verifies the App/DB archive config identity and decompressed layer hashes,
and the actual OCI Stack Compose bytes. Compose 1.1 Stack is expected to
contain exactly one canonical pinned Compose file, no extra env layer.
The verifier checks all nine service references and compares the complete
signed canonical configuration. OCI manifest, config and layer integrity
are checked separately from local image IDs and archive checksums.

Download the successful final artifact into a fresh directory, containing
all build files plus `OCI-MANIFESTS.json` and `OCI-MANIFESTS.sigstore.json`.
Set delivery to that directory.

```bash
python3 "$trusted_source/scripts/ci/release_trust.py" verify-release \
  --directory "$delivery" --version "$version" --revision "$approved_sha" \
  --run-id "$approved_run" --run-attempt "$approved_attempt" --phase staged
```

The signed OCI mapping binds the exact producer checksum manifest, App, DB
and Stack manifest digests, staging tag, intended final tag and registry
verification invocation. Its signer identity is
`release-finalize.yml@refs/tags/<version>`. The original checksums and build
provenance remain immutable. The mapping signature covers all three OCI
artifacts through their immutable registry digests.

## Final publication and post-publication verification

After accepting the final proof, the owner may explicitly authorize promotion
and GitHub Release publication. The command checks the successful producer
and finalizer runs, all files, signatures, provenance and staging digests
before performing any promotion. It refuses existing final version tags.
ORAS assigns the version tags to the already verified manifest digests.
Each tag is verified again after promotion. The command creates a draft
GitHub Release using the exact version section of `docs/RELEASE_NOTES.md`
from the approved source, followed by the generated online Compose and its
verified Stack layer digest. Missing, empty or duplicate version notes block
promotion. The full source release notes are included in the signed installation kit.
The command verifies downloaded draft files and then publishes the release.
There is no atomic transaction spanning the three GHCR tags and GitHub
Release. If an operation fails, stop and inspect the existing partial staging,
promotion or draft state. There is no automatic re-tagging or retry.

```bash
python3 "$trusted_source/scripts/ci/release_trust.py" publish \
  --directory "$delivery" --version "$version" --revision "$approved_sha" \
  --run-id "$approved_run" --run-attempt "$approved_attempt" \
  --confirm "$version@$approved_sha"
```

From an independent authorized environment, download the final release and
verify the complete immutable set again using `--phase published` instead
of `--phase staged`. Verify raw OCI bytes by digest and confirm final tags
identify those bytes. Run the approved Published Smoke separately.
Only install using the verified version and digest. The stable artifact
trust check is independent of the functional deployment acceptance.

## OIDC smoke

The separate **Release signing OIDC smoke** workflow runs an owner-approved
test on main. Hosted run `50508746641` succeeded during ST.3 acceptance after
PR #11 was integrated. This verifies the synthetic GitHub OIDC signing flow.
The actual Stable release still requires successful build and registry
verification for its approved commit, version, run and attempt.
The repository stays private. The workflow signs only a small synthetic
text payload and synthetic attestation in the distinct
`release-signing-smoke.yml@refs/heads/main` identity. A second job independently
checks the exact artifact ID, producer run and transport SHA-256 through the
GitHub API, verifies the certificates and rejects a different identity, a different
issuer and modified payload/provenance. No real release artifacts or GHCR
writes are involved.

```bash
gh workflow run release-signing-smoke.yml --repo yaretsuo/gocloudengine --ref main
gh run list --repo yaretsuo/gocloudengine --workflow release-signing-smoke.yml --limit 5
# Select this invocation's actual run ID.
: "${smoke_run:?set the exact smoke run ID}"
gh run watch "$smoke_run" --repo yaretsuo/gocloudengine --exit-status
gh run view "$smoke_run" --repo yaretsuo/gocloudengine
```

For publication, retain the successful standalone audit and tag build
identities with the artifacts. A later failed audit is a release review blocker
under the existing security policy.

A successful local fixture test uses an ephemeral test CA and is not evidence
of GitHub OIDC availability. Preserve the actual smoke run result separately.

References: [Cosign](https://docs.sigstore.dev/cosign/),
[Fulcio certificate extension definitions](https://github.com/sigstore/fulcio/blob/main/docs/oid-info.md),
[SLSA provenance](https://slsa.dev/spec/v1.2/build-provenance),
[ORAS tag](https://oras.land/docs/commands/oras_tag/) and
[Compose OCI publishing](https://docs.docker.com/compose/how-tos/oci-artifact/).
