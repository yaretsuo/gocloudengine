# Go 1.27.4 security update

2026-11-11, branch `fix/ci-playwright-apt`, starting HEAD `1c3cff8`. This is an
uncommitted working-tree update. PR #3 CI passed on that HEAD, but its dependency
audit blocked both runtime and test gates (exit 10) for reachable
GO-2026-6859 / CVE-2026-97054 in Go 1.27.3 `net/http`.

## Pins and source verification

- `go.mod` requires Go 1.27.4. All CI, security and release jobs use
  `actions/setup-go` with `go-version-file: go.mod` and `GOTOOLCHAIN: local`.
  `release.py` requires `go env GOVERSION` to be exactly `go1.27.4`.
- The Docker builder and `scripts/ci/images.lock.json` use
  `golang:1.27.4-alpine@sha256:0a5f7fe796599ff487605987432e7619ae45beeb2fba4c2ce0b907879932aebf`.
  Docker Hub identifies this as the `1.27.4-alpine3.24` multi-platform index;
  its linux/amd64 manifest is
  `sha256:ea30e25680a5470bac02b08bb0e0a735fb75bd0ab7d431b9b95ee0abef362586`,
  with `GOLANG_VERSION=1.27.4`.
- The official `go1.27.4.linux-amd64.tar.gz` SHA-256 published by Go is
  `7226736c2339719cda28fbf3a54d71aa63bcefe376e98cef00034268dab24840`.
  It is documented for provenance; this checkout does not download or pin that
  archive. No independent local archive checksum was claimed.
- `go.sum`, pinned CI tools/actions and all other image digests are unchanged.
  Historical Go 1.27.3 references in older implementation reports describe
  their original validation and are not active pins.

Sources: [Go releases](https://go.dev/dl/),
[Go release history](https://go.dev/doc/devel/release),
[Docker Hub builder metadata](https://hub.docker.com/layers/library/golang/1.27.4-alpine3.24/images/sha256-ea30e25680a5470bac02b08bb0e0a735fb75bd0ab7d431b9b95ee0abef362586).

## Local verification

| Check | Result | Evidence or limit |
|---|---|---|
| `scripts/ci/check.py` | PASS | gofmt, module verification/tidy, Go/Docker/Actions pin consistency |
| `go vet -mod=readonly ./...` | PASS | Host Go `go1.27.4-X:nodwarf5` |
| `go vet -mod=readonly -tags=integration ./...` | PASS | PostgreSQL integration code compiled for vet |
| Go unit and race, packages without local listeners | PASS subset | Both modes passed for non-network packages |
| Full Go unit and race | SKIP locally | Runs reached tests using `httptest` and failed because this sandbox forbids `listen` on loopback |
| PostgreSQL integration execution | SKIP locally | Even `go test -tags=integration -run '^$' ./...` reaches `TestMain` and fails Docker provider setup on the denied socket |
| Production and test binary build-info | PASS locally | `go build ./cmd/app` and `go test -c ./internal/httpx` both report `go1.27.4-X:nodwarf5`; host build is an Arch variant, not official release attestation |
| Python CI tests and syntax | PASS | 35 tests; `python3 -m py_compile scripts/ci/*.py` |
| actionlint and `git diff --check` | PASS | Workflow syntax and whitespace |
| Full image build and runtime/test vulnerability gates | SKIP locally | Docker API denies socket access; direct govulncheck stops on `vuln.go.dev` DNS failure. Previous exit 10 remains unresolved until a new scan passes |
| Official Go release candidate | SKIP locally | Installed host Go is `go1.27.4-X:nodwarf5`; `release.py` correctly rejects it because the strict guard requires exact `go1.27.4` |

The official-image builder and GitHub setup-go route must be verified by CI on a
new commit. The next dependency audit must show both gates PASS on that exact
commit. This update neither accepts findings nor changes gate behavior.

## GitHub verification after an authorized commit and push

The PR's normal CI runs on the new PR head. Confirm all jobs, including PostgreSQL
16/17 and Chromium, passed on that SHA. Then dispatch the dependency audit on
the same branch; rerunning the old failed run would audit the old commit.

```bash
gh pr checks 3 --watch
gh workflow run security.yml --ref fix/ci-playwright-apt
gh run list --workflow security.yml --branch fix/ci-playwright-apt --limit 5
gh run watch RUN_ID --exit-status
gh run view RUN_ID --log
```

Check the audit's recorded `artifacts/security/revision.txt` against the new
branch HEAD and inspect both named runtime and test gate steps. Do not treat an
incomplete scan, a scanner error, or the prior Go 1.27.3 result as PASS.
