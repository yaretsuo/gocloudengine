# Stable release verification

Stable distributions use keyless signatures from the approved GitHub Actions
workflow. RC5 archives predate this signing contract. A dispatch build remains
a development candidate. The owner selects the exact successful Stable tag
build, revision, run ID and attempt. The following instructions apply to the
signed Stable distribution produced by those workflows.

The verifier expects a private repository. GHCR packages can stay private. Fulcio and Rekor are
public services. The release identity, source repository, Git ref, commit,
invocation, certificate, digest, signing time and attestation metadata may be
publicly visible. Production credentials and private diagnostic logs are
excluded from the signing payload. No GitHub Enterprise Cloud attestation
entitlement is required by this workflow.

## v1.2.0 release checklist

Use this checklist for owner review. Record approvals and completed runs in
the release record. Local acceptance alone cannot authorize publication.

- [x] Local acceptance passed on 2026-12-31. The unsigned candidate at
  `38602c9887f11ff794cc130091c367bed47a5610` passed 10/10 checks.
  Retain the V1.2-O report, image identities and checksums with the release record.
- [x] Direct migration from the RC5 release binary passed on PostgreSQL 16.16
  and separately on 17.11. The P.2 test checked schema 18 → 23, a second
  migration run, prior data, versions, file hashes, partial upload and fsck.
- [ ] Review the [notes](RELEASE_NOTES.md#v120), [upgrade](UPGRADE.md) and
  changes since acceptance. Integrate through the reviewed PR and approve
  the resulting full `main` SHA containing these docs. Confirm PR checks
  and main push CI. Keep the existing v1.0.0 tag untouched.
- [ ] Record the owner-run standalone audit, [OIDC smoke](#oidc-smoke) and
  build-only results. Verify the exported archives locally before tagging.
- [ ] Approve the new v1.2.0 tag. Require all five reusable CI jobs, candidate,
  `sign` and `verify-signatures`. Verify the downloaded signed payload.
- [ ] Approve staging. Record App, DB and Stack manifest digests, run the
  tag finalizer and verify the signed mapping against staging.
- [ ] Explicitly approve promotion and release. Independently download and
  verify the published assets, tags and online Compose. Run Published Smoke.

The dedicated Debian 13.8 amd64 VM had 1 GiB RAM, 1 vCPU and no swap.
The 929.912 s run covered upload resume, version history and quota across
paired restore. It recorded 797 samples without sampling errors, three planned
restarts, no OOM events and no unplanned restarts. VM memory peaked at
615.55 MiB with 284.62 MiB minimum available. App memory peaked at 352.05 MiB
against a 352 MiB limit. Local image identities do not establish registry
digests or a signed producer identity.

For operators, start at [preflight](#owner-preflight). For installation,
use [independent build verification](#independent-build-verification) and
[online Compose verification](#online-installation-compose).

## Build provenance v1

Only a successful Stable tag push can supply the release payload.
The signing job checks the producer job, standalone audit and required gates
through the GitHub API and verifies the downloaded artifact ID and transport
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
Use the new v1.2.0 tag only after the approved build-only archive gate passes
on the exact new release commit.

## Actions storage plan for v1.2.0

Use one PR from `feat/v1.2.0` to `main`. Its history includes the v1.1.0
changes. Skip the intermediate release. Run the seven workflows in order,
waiting for each result. Both release builds include reusable CI.

| Runs | Work | Large artifacts retained at the peak |
| --- | --- | --- |
| 1–2 | PR CI, then push CI on the approved integration commit | None |
| 3–4 | Manual audit and OIDC smoke on that same commit | None |
| 5 | Build-only dispatch and local archive verification | Dispatch diagnostics |
| 6 | Approved tag push, producer, signing and signature verification | Payload, tag diagnostics and signed build |
| 7 | After staging, dispatch the tag finalizer with the exact signed artifact ID | Payload, signed build and final delivery |

Plan in decimal MB. The local candidate compressed to about 158 MB using
DEFLATE level 6. Diagnostics also contain logs and security results. Three
large uploads need roughly 474 MB plus diagnostics overhead, CI artifacts and
other account usage. Without cleanup five copies would need about 790 MB.
These are estimates. Before dispatch and again before tagging and finalizing,
check account storage and inventory all pages of live artifacts by
`size_in_bytes`. Include other repositories and any concurrent uploads.
[GitHub storage accounting](https://docs.github.com/en/billing/concepts/product-billing/github-actions)
can lag by 6–12 hours. Deletion does not reverse accrued usage.

1. After verifying the build-only archives, save the dispatch diagnostics
   locally. With owner authorization remove only that
   `release-diagnostics-RUN-ATTEMPT` by artifact ID. Wait for capacity to
   recover **before tagging**. Use its actual ZIP size to budget three large
   uploads plus the tag run's CI and a margin for variation. Signing starts
   automatically, so budget for all three at once.
2. Keep the tag diagnostics until the entire producer run, including
   `verify-signatures`, succeeds and the signed build is independently verified.
   Archive the tag diagnostics and, with authorization, remove only that
   diagnostics ID. Recheck capacity before finalization. Budget the current
   total including payload and signed build plus one more signed-size ZIP
   with room for OCI proofs. Stop if either projected peak lacks headroom
   under 500 MB. Wait for expiry or arrange additional capacity.
3. Preserve `release-payload-*` and `release-signed-*` on GitHub through
   publication and post-publication verification. The finalizer downloads
   the signed artifact. Publication rechecks both artifact IDs and digests
   against GitHub. Keep `release-final-*` through independent download,
   published verification and Published Smoke. Archive all three and retain
   the run records, approvals and audit evidence. Let normal retention apply
   after successful verification. Finish before any required artifact expires.

For each archive, record repository, SHA, event, run ID, attempt, artifact
name, ID, size and digest. Download the original ZIP and metadata via the
[artifact API](https://docs.github.com/en/rest/actions/artifacts) into protected
storage outside the checkout. Verify ZIP SHA-256 against the API digest,
test ZIP integrity and verify the extracted contents. Retain the metadata
and hashes with the archive. A directory extracted by `gh run download`
alone cannot reproduce the ZIP digest. Recheck the exact ID before removal.
Never delete a workflow run, use a bulk purge or retry a tag to reclaim space.

## Owner preflight

Use an authorized Linux amd64 release host with Bash, Python 3.11+, Git,
GitHub CLI, Docker and Compose supporting OCI 1.1 publication. Use the
tested tool versions in `scripts/ci/docker.lock.json` for release work.
Use a trusted checkout with the canonical repository as `origin`, a private
working directory outside the checkout, and an isolated Docker store.
Keep the repository private. Use the owner account `yaretsuo` for dispatch,
tag push and any reruns. Ensure both actor and triggering actor match.
Keep access to GHCR and GitHub available through final verification.
Release artifacts expire after 30 days and synthetic smoke artifacts after seven.
The commands use GitHub CLI's built-in JSON filters. If a new run is not yet
listed, repeat only the listing command.

Run one block at a time in the same Bash session. Stop on any failure,
unexpected skip, ambiguous run, changed SHA or missing evidence. Keep the
run IDs, attempts and artifact IDs in the release record. Choose runs by
the actual invocation, event, ref and approved SHA, never by position alone.

```bash
set -euo pipefail
umask 077
repo=yaretsuo/gocloudengine
version=v1.2.0
: "${approved_sha:?set the owner-approved full main commit after integration}"
trusted_source=$(git rev-parse --show-toplevel)
cd "$trusted_source"
work=$(mktemp -d)
test "$(gh api user --jq .login)" = yaretsuo
test "$(gh api "repos/$repo" --jq .private)" = true
check_main() {
  test "$(git rev-parse HEAD)" = "$approved_sha"
  test -z "$(git status --porcelain)"
  test "$(gh api "repos/$repo/git/ref/heads/main" --jq .object.sha)" = "$approved_sha"
}
check_main
accepted_sha=38602c9887f11ff794cc130091c367bed47a5610
git diff --stat "$accepted_sha" "$approved_sha"
gh pr checks "${pr_number:?set the reviewed PR number}" --repo "$repo"
gh run list -R "$repo" -w ci.yml -e push -b main -c "$approved_sha"
```

Check the actual delta against the accepted source. Resolve any changes
outside reviewed documentation before proceeding. Use this helper to wait
for each selected run and inspect the exact attempt and job conclusions.

```bash
review_run() {
  local id=$1 workflow=$2 event=$3 ref=$4
  [[ "$id" =~ ^[0-9]+$ ]]
  gh run watch "$id" -R "$repo" --exit-status
  gh run view "$id" -R "$repo"
  local workflow_id
  workflow_id=$(gh api "repos/$repo/actions/workflows/$workflow" --jq .id)
  attempt=$(gh run view "$id" -R "$repo" --json attempt --jq .attempt)
  [[ "$attempt" =~ ^[1-9][0-9]*$ ]]
  test "$(gh api "repos/$repo/actions/runs/$id/attempts/$attempt" \
    --jq '[.workflow_id, .event, .head_branch, .head_sha, .conclusion] | map(tostring) | join(" ")')" = \
    "$workflow_id $event $ref $approved_sha success"
  if [[ "$workflow" != ci.yml ]]; then
    test "$(gh api "repos/$repo/actions/runs/$id/attempts/$attempt" \
      --jq '[.actor.login, .triggering_actor.login] | join(" ")')" = "yaretsuo yaretsuo"
  fi
  printf 'Run %s attempt %s\n' "$id" "$attempt"
  gh run view "$id" -R "$repo" --attempt "$attempt" --json jobs \
    --jq '.jobs[] | [.name, .conclusion] | @tsv'
}
review_run "${ci_run:?set main push CI run ID}" ci.yml push main
```

Require Go unit/race/vet/lint/dependencies including release trust regressions,
both PostgreSQL 16 and 17 SQL race jobs, Chromium and Firefox against the real
backend, and assets/nonroot image/production/restore/dev smoke. The SQL matrix
does not change the deployment pin of PostgreSQL 16.16. During release runs,
the versioned candidate performs the production restore drill.

### Audit, signing smoke and unsigned build

```bash
check_main
gh workflow run security.yml -R "$repo" --ref main
gh run list -R "$repo" -w security.yml -e workflow_dispatch -b main -c "$approved_sha"
```

```bash
review_run "${audit_run:?set standalone audit run ID}" security.yml workflow_dispatch main
gh run view "$audit_run" -R "$repo" --attempt "$attempt" --json jobs \
  --jq '.jobs[].steps[] | [.name, .conclusion] | @tsv'
```

Require `audit`, the runtime gate and test/upstream module-graph gate to pass.
Scheduled checks, PR labels and evidence collection alone cannot satisfy the
manual audit. Signing selects the latest manual audit for the exact SHA.
Any later failed audit blocks review. Preserve all HIGH/CRITICAL and reachability
gates.

#### OIDC smoke

The separate owner-only smoke on `main` exercises real OIDC with a synthetic
payload and attestation. Require both `smoke-sign` and `smoke-verify`.
The second job checks the artifact ID, producer, transport digest and claims,
and rejects the wrong identity, issuer and modified data. It uses
`release-signing-smoke.yml@refs/heads/main` and has no GHCR writes.
Historical ST.3 run `50508746641` and local fixture tests cannot establish
the current release's signing identity. Retain the smoke result separately.

```bash
check_main
gh workflow run release-signing-smoke.yml -R "$repo" --ref main
gh run list -R "$repo" -w release-signing-smoke.yml -e workflow_dispatch -b main -c "$approved_sha"
```

```bash
review_run "${smoke_run:?set OIDC smoke run ID}" release-signing-smoke.yml workflow_dispatch main
```

#### Build-only dispatch

```bash
check_main
gh workflow run release.yml -R "$repo" --ref main -f version="$version"
gh run list -R "$repo" -w release.yml -e workflow_dispatch -b main -c "$approved_sha"
```

```bash
review_run "${candidate_run:?set build-only run ID}" release.yml workflow_dispatch main
candidate_attempt=$attempt
gh run download "$candidate_run" -R "$repo" \
  -n "release-diagnostics-$candidate_run-$candidate_attempt" -D "$work/diagnostics"
candidate_dist="$work/diagnostics/dist"
(cd "$candidate_dist" && sha256sum --strict -c SHA256SUMS)
python3 "$trusted_source/scripts/ci/release_trust.py" verify-candidate \
  --directory "$candidate_dist" --version "$version" --revision "$approved_sha" \
  --run-id "$candidate_run" --run-attempt "$candidate_attempt"
```

If the diagnostics archive has a different root, locate its single `dist`
tree containing `deployment/compose.yaml` before verifying it. Review binary
reproducibility, both image inventories, SBOMs, production
restore, lightweight, offline Compose and token-only setup evidence. Require
runtime, test and deployment DB vulnerability gates, export/checksums and
`Verify exported release archives`. The dispatch skips Stable payload upload
and signing. Never promote diagnostics or local acceptance images.
Complete the [dispatch cleanup](#actions-storage-plan-for-v120) before tagging.

### Owner-approved tag and producer

Only after approval, check the tag is absent locally and remotely and push
only that new ref. Never force, move or reuse a tag after a failure.

```bash
check_main
test -z "$(git tag --list "$version")"
remote_tag=$(git ls-remote --refs origin "refs/tags/$version")
test -z "$remote_tag"
git tag "$version" "$approved_sha"
git push origin "refs/tags/$version:refs/tags/$version"
gh run list -R "$repo" -w release.yml -e push -c "$approved_sha"
```

```bash
review_run "${approved_run:?set tag push producer run ID}" release.yml push "$version"
approved_attempt=$attempt
signed_name="release-signed-$approved_run-$approved_attempt"
signed_artifact_id=$(gh api "repos/$repo/actions/runs/$approved_run/artifacts?per_page=100" \
  --jq ".artifacts[] | select(.name == \"$signed_name\" and .expired == false) | .id")
[[ "$signed_artifact_id" =~ ^[1-9][0-9]*$ ]]
printf 'Signed artifact ID %s\n' "$signed_artifact_id"
delivery="$work/signed"
python3 "$trusted_source/scripts/ci/release_trust.py" verify-signed-run \
  --directory "$delivery" --version "$version" --revision "$approved_sha" \
  --run-id "$approved_run" --run-attempt "$approved_attempt" --artifact-id "$signed_artifact_id"
```

Require the five `verify / …` jobs and all candidate gates again, including
`Prepare trusted release payload` and `Upload successful payload`. Check that
`sign` and `verify-signatures` both succeeded before accepting the signed
artifact. Keep the producer run and attempt for all subsequent verifier calls.
The finalizer has its own run and attempt for artifact selection only.

## Independent build verification

Use the signed build from the previous step. For an already published
release, download all assets as shown in [Online installation Compose](#online-installation-compose)
and substitute `verify-offline` for `verify-build` below.

Establish the trusted commit, tag and producer run/attempt through the
owner's approved release record. Obtain a clean checkout of that exact source revision through
a trusted channel. Run the verifier from that source before executing tools
or scripts from the downloaded distribution.

```bash
set -euo pipefail
version=v1.2.0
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

The offline check verifies the signed OCI mapping as well as build signatures,
provenance and archive identity. Use `verify-release` for live registry checks.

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

## Staging and registry proof

Only the owner performs registry writes. The payload must come from the
successful tag build and independent signature verification job. Authentication
to private GHCR uses the existing authorized Docker/ORAS client context.
Ensure serialized publishing and use an isolated Docker store or unused
local release tags. The commands below are intended for an approved future
release.

`bundle.py` renders `deploy/oci/compose.yaml` once for the signed offline
file and installation kit. After owner approval, `stage` verifies the producer,
signatures and payload, loads the signed archives and pushes App and DB under
`stage-RUN-ATTEMPT`. It refuses existing staging or final tags. It reads back
each registry manifest and checks the config and decompressed layers against
the signed archive. `release_oci.pinned_compose` appends those two manifest
digests to the versioned image references. Docker IDs, archive hashes and
local acceptance digests cannot supply these values.

Compose publishes the resulting bytes as a temporary OCI 1.1 Stack with
the ops profile and no environment file or credentials. Authorized package
readers can access staged versions. Promotion retains the same manifests.

```bash
python3 "$trusted_source/scripts/ci/release_trust.py" stage \
  --directory "$delivery" --version "$version" --revision "$approved_sha" \
  --run-id "$approved_run" --run-attempt "$approved_attempt" \
  --confirm "$version@$approved_sha"
```

Record the three actual staging manifest digests printed by the command.
Confirm [tag diagnostics cleanup and finalizer capacity](#actions-storage-plan-for-v120).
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
The verifier checks all eight service references against the full canonical
configuration. App supplies `app` and `secrets-init`. DB supplies `db`,
`db-bootstrap`, `migrate`, `db-grants`, `backup` and `restore`. OCI manifest, config and layer integrity
are checked separately from local image IDs and archive checksums.

Require the `finalize` job to succeed. Select the matching tag dispatch and
download the complete payload including `OCI-MANIFESTS.json` and
`OCI-MANIFESTS.sigstore.json` into a fresh directory.

```bash
gh run list -R "$repo" -w release-finalize.yml -e workflow_dispatch -c "$approved_sha"
```

```bash
review_run "${final_run:?set finalizer run ID}" release-finalize.yml workflow_dispatch "$version"
final_attempt=$attempt
delivery="$work/final"
gh run download "$final_run" -R "$repo" -n "release-final-$final_run-$final_attempt" -D "$delivery"
python3 "$trusted_source/scripts/ci/release_trust.py" verify-offline \
  --directory "$delivery" --version "$version" --revision "$approved_sha" \
  --run-id "$approved_run" --run-attempt "$approved_attempt"
(cd "$delivery" && sha256sum --strict -c SHA256SUMS)
python3 "$trusted_source/scripts/ci/release_trust.py" verify-release \
  --directory "$delivery" --version "$version" --revision "$approved_sha" \
  --run-id "$approved_run" --run-attempt "$approved_attempt" --phase staged
```

Compare the verified `finalizer.run_id`, `finalizer.run_attempt`,
`finalizer.signed_artifact.id` and three `images.*.manifest_digest` values
in `OCI-MANIFESTS.json` to the release record before approving promotion.

```bash
python3 - "$delivery/OCI-MANIFESTS.json" "$final_run" "$final_attempt" "$signed_artifact_id" \
  "$app_digest" "$db_digest" "$stack_digest" <<'PYTHON'
import json, pathlib, sys
record = json.loads(pathlib.Path(sys.argv[1]).read_bytes())
job = record["finalizer"]
identity = [job["run_id"], job["run_attempt"], job["signed_artifact"]["id"]]
digests = [record["images"][role]["manifest_digest"] for role in ("app", "db", "stack")]
if list(map(str, identity)) + digests != sys.argv[2:]:
    raise SystemExit("Finalizer or staged manifest mismatch")
PYTHON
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
The command verifies downloaded draft files, checks the remote tag again and
then publishes the release. There is no separate approval prompt at draft time.
There is no atomic transaction spanning the three GHCR tags and GitHub
Release. If an operation fails, stop and inspect the existing partial staging,
promotion or draft state. There is no automatic re-tagging or retry.

```bash
python3 "$trusted_source/scripts/ci/release_trust.py" publish \
  --directory "$delivery" --version "$version" --revision "$approved_sha" \
  --run-id "$approved_run" --run-attempt "$approved_attempt" \
  --confirm "$version@$approved_sha"
```

## Online installation Compose

For registry-based installation, run the complete verification on a trusted
connected machine using the approved release record and source checkout
described above. Verification requires the complete signed payload, including
the archives, and retrieves the published OCI graphs from the registry. It checks all signatures, provenance, SHA-256 checksums, image
archive identity and the signed OCI mapping.

The release pipeline appends the exact digest-pinned Compose bytes to the
approved release notes. The verifier exports those same bytes after
successful published-registry verification. From an
independent authorized environment, use a trusted clean checkout of the
approved SHA with the local release tag and the owner's producer record.
Download into a fresh directory and export outside it.

```bash
set -euo pipefail
repo=yaretsuo/gocloudengine
version=v1.2.0
: "${trusted_source:?set absolute path to the trusted clean checkout}"
: "${approved_sha:?set approved full release SHA}"
: "${approved_run:?set approved tag producer run ID}"
: "${approved_attempt:?set approved tag producer attempt}"
work=$(mktemp -d)
delivery="$work/published"
online_compose="$work/compose.yaml"
gh release download "$version" -R "$repo" --dir "$delivery"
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

### Published Smoke

Compare the printed digest with the release body and the verified
`images.stack.layer.digest` in `OCI-MANIFESTS.json`. Check the published
YAML byte for byte. With owner approval, run the deployment drill on a
disposable Linux amd64 host with pull access, separate from production.
It creates and removes two temporary Compose projects and their volumes.

```bash
gh release view "$version" -R "$repo" --json body > "$work/release.json"
python3 - "$work/release.json" "$online_compose" "$delivery/OCI-MANIFESTS.json" <<'PYTHON'
import hashlib, json, pathlib, sys
notes, compose, mapping = map(pathlib.Path, sys.argv[1:])
body = json.loads(notes.read_bytes())["body"]
digest = json.loads(mapping.read_bytes())["images"]["stack"]["layer"]["digest"]
data = compose.read_bytes()
if digest != "sha256:" + hashlib.sha256(data).hexdigest() or digest not in body:
    raise SystemExit("Compose digest mismatch")
if body.count("```yaml\n") != 1 or "```yaml\n" + data.decode() + "```" not in body:
    raise SystemExit("Published Compose differs from verified export")
PYTHON
python3 "$trusted_source/test/acceptance/compose_deployment.py" "$online_compose"
```

Record readiness, setup and replay rejection, clean schema 23, transfers,
restart and paired recovery. Preserve the approved release record, bundles,
digests and smoke outcome. Investigate any discrepancy before rollout.

## References

[Cosign](https://docs.sigstore.dev/cosign/),
[Fulcio certificate extension definitions](https://github.com/sigstore/fulcio/blob/main/docs/oid-info.md),
[SLSA provenance](https://slsa.dev/spec/v1.2/build-provenance),
[ORAS tag](https://oras.land/docs/commands/oras_tag/) and
[Compose OCI publishing](https://docs.docker.com/compose/how-tos/oci-artifact/).
