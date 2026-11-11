# B7 — A14/A20: CI, regression testing and reproducible release candidates

This document records historical B7 validation on earlier revisions and toolchains.
For the current Go 1.27.4 pin and its verification status, see
[Go 1.27.4 security update](GO_1_27_4_SECURITY.md).

## B7.10 — Release Acceptance A20

2026-11-09, исходный опубликованный HEAD **db1f3df7219920675341897c1b8036b850dedd12**,
`b7-ci-security`, PR #1. B7.9 documentation changes уже присутствовали в рабочем
дереве и сохранены. Текущая матрица — эта секция; B7.9 и ниже являются историей.

**B7.10 local release acceptance / локальная A20 acceptance: PASS.** Пользователь
подтвердил полный host dry-run точного SHA db1f3df. Evidence:
`/tmp/gce-b710.ags7aBqR/candidate`. **B7 остаётся BLOCKED только до подтверждения
standalone GitHub Security**, статус которого — **INCOMPLETE**. Выполнение
удалённого release workflow не подтверждено и не заявляется; local PASS не
подменяет GitHub Actions execution или разрешение на production deployment.
Application/SQL/browser tests не повторялись: пользователь подтвердил CI 5/5 PASS.

### Подтверждённые результаты

| Проверка | Статус | Что реально подтверждено |
|---|---|---|
| Существующий CI db1f3df, PG16/17, browser/E2E, Go race/vet/lint, smoke | **PASS ранее**, без повторов | Подтверждение пользователя; не повторный запуск B7.10 |
| Официальное происхождение Go 1.27.3 и published archive SHA-256 | **PASS metadata** | Получен официальный go.dev download JSON; имя, platform, размер и hash ниже |
| Целостность скачанного Go archive / фактический official go version | **PASS host** | Подтверждены официальный Go 1.27.3 и целостность архива; build-info содержит go1.27.3 |
| Изолированный checkout exact SHA | **PASS host** | db1f3df7219920675341897c1b8036b850dedd12, dirty=false |
| Pinned Docker builder route / candidate image | **PASS configuration / host build** | Host candidate успешно собран и проверен; первоначальный sandbox denial не является результатом host validation |
| Воспроизводимость binary и release archive | **PASS host** | Две сборки бинарника и архива идентичны; repeated_build_equal=true |
| Image/binary equality / production smoke и paired restore | **PASS host** | runtime.json: binary_equal=true, UID 65532:65532; smoke/restore подтверждены пользователем |
| Четыре CycloneDX SBOM / acceptance-manifest / SHA256SUMS | **PASS host** | Все четыре SBOM и acceptance-manifest.json присутствуют, полная SHA256SUMS verification подтверждена |
| Local runtime/test security gates | **PASS host** | Текущий candidate: completed=true, runtime=PASS, test=PASS. Это не standalone GitHub workflow PASS |
| Standalone security GitHub execution | **INCOMPLETE** | Остаётся до реального запуска и проверки run/job/step evidence; local gates не засчитываются как GitHub execution |
| Удалённый release workflow | **INCOMPLETE / execution не подтверждён** | Host dry-run подтверждает локальную A20 acceptance, а не факт запуска release.yml в GitHub |
| Opt-in PR security workflow | **PASS static** | actionlint exit 0; точный checkout/audited revision, read-only token, same-repo condition. GitHub behavior ещё не исполнялся |
| Новые application/security test failures | **FAIL нет подтверждённых** | Docker/DNS denial — ограничения среды, не успешные проверки |
| git diff --check / shell syntax host instructions | **PASS** | Проверены локально; фактический dry-run не подменён syntax check |

### Подтверждённый host validation

Итог пользователя: **PASS: B7.10 local release acceptance** на точном опубликованном
SHA **db1f3df7219920675341897c1b8036b850dedd12**, без публикации. Evidence directory:
`/tmp/gce-b710.ags7aBqR/candidate`.

При обновлении документа прочитаны build-info.json, runtime.json,
acceptance-manifest.json и security/summary.json; их SHA/version/state согласованы:

- Version: `dry-run-db1f3df-ags7aBqR`, официальный `go1.27.3`, clean checkout
  (`dirty=false`), `repeated_build_equal=true`.
- Binary SHA-256:
  `92b782add4df27390d3c663ea04e755ddc22d30777d58bd0c8df8b090db14a1a`.
- Image ID:
  `sha256:2371a341a2b1760f1c83163311c0e4d7c16f7b86007148dcf691dcb76f5dcc81`;
  image revision label совпадает с db1f3df, `binary_equal=true`.
- SBOM: `go.cdx.json`, `browser.cdx.json`, `image.cdx.json`,
  `security/modules.cdx.json` — все четыре CycloneDX inventories присутствуют.
- `acceptance-manifest.json`: runtime_gate=PASS, test_gate=PASS,
  publication=false; security summary: completed=true, оба gates PASS.
- Две идентичные binary/archive сборки, production smoke/restore и полная
  SHA256SUMS verification подтверждены host validation пользователя.

Тяжёлые проверки и hashing всего image archive при documentation update не
повторялись. Локальный A20 release blocker закрыт. Standalone GitHub Security
остаётся INCOMPLETE; удалённый release workflow не объявлен выполненным.
В этом обновлении изменён только данный документ; подготовленные security.yml,
README.md и DESIGN.md сохранены без изменений, что проверено их SHA-256.
Код/scripts не менялись, git diff --check PASS; commit/push/merge не выполнялись.

### Официальный toolchain без изменения Arch Linux

1. **Рекомендуется официальный Linux/amd64 archive в отдельном каталоге.**
   Источник [Go download API](https://go.dev/dl/?mode=json&include=all):
   `go1.27.3.linux-amd64.tar.gz`, **70588678 bytes**, SHA-256
   `65efbc80fdc1fa2cd2631cad5b481777a68e8725f34e89f50fc6ac714e379b40`.
   Сначала сравнить эти pinned metadata и bytes, затем extract в пустую private
   директорию и проверить настоящий `go version`, GOVERSION и GOROOT. PATH
   меняется только в текущем shell; /usr/bin/go и pacman не затрагиваются.
2. **Альтернатива — существующий Docker Official Image**, уже зафиксированный:
   `golang:1.27.3-alpine@sha256:fa3d596898d9f126af7c01d14ee7597bab3f39cccf392ef36b69fe77cd681f18`.
   [Provenance](https://hub.docker.com/_/golang), lock — images.lock.json.
   Docker pull проверяет content digest; затем проверяются RepoDigests и actual
   go env внутри image. Сам по себе builder не содержит всего host release
   окружения Python/git; он не заменяет release.py запуском одного go build.
   Копирование Alpine toolchain в Arch без проверки совместимости не предлагается.

**Первоначальные sandbox ограничения (не host validation):** `docker version` дал
`permission denied ... /var/run/docker.sock`; дальнейших Docker calls не было.
Прямой urllib запрос к go.dev дал `Temporary failure in name resolution`.
Официальные metadata доступны через web tool, но это не загрузка/проверка 70MB
archive. Версия Go не подменялась, guard release.py и checksum validation не
отключались. Эти ограничения относились к запуску агента и впоследствии закрыты
успешным host dry-run для local acceptance. Старые dirty dist artifacts не засчитаны.

### Точный последовательный host dry-run на db1f3df

Ниже команды воспроизведения для Arch Linux amd64, подготовленные агентом.
Host validation теперь подтверждена выше; повторно команды не запускались. Они используют
существующие release.py/image.py/scan.py/b2_smoke.py, не создают второй runner
и не повторяют Go/SQL/browser suites. Исходный checkout с незакоммиченными docs
не изменяется: создаётся отдельный local clone, затем detached checkout ровно
db1f3df. Нет stash, commit, push, Git tag или registry publication. Требуются
Docker 29.9.3+, curl, git, Python 3, tar, gzip, openssl и доступ к official sources.
Сохранять одну shell session между блоками. Не запускать другие тяжёлые jobs
параллельно. При любой ошибке остановиться; evidence оставить для разбора.

```sh
set -euo pipefail
gce_b710_repo=/home/yaretsuo/gocloudengine
export GCE_B710_SHA=db1f3df7219920675341897c1b8036b850dedd12
export GCE_B710_ROOT="$(mktemp -d /tmp/gce-b710.XXXXXXXX)"
mkdir -p "$GCE_B710_ROOT/toolchain" "$GCE_B710_ROOT/evidence"
curl --fail --show-error --location --proto '=https' --proto-redir '=https' \
  --connect-timeout 15 --max-time 300 'https://go.dev/dl/?mode=json&include=all' \
  --output "$GCE_B710_ROOT/go-downloads.json"
curl --fail --show-error --location --proto '=https' --proto-redir '=https' \
  --connect-timeout 15 --max-time 300 https://go.dev/dl/go1.27.3.linux-amd64.tar.gz \
  --output "$GCE_B710_ROOT/go.tar.gz"
python3 - <<'PY_GO_VERIFY'
import hashlib, json, os
from pathlib import Path
root = Path(os.environ['GCE_B710_ROOT'])
pin = '65efbc80fdc1fa2cd2631cad5b481777a68e8725f34e89f50fc6ac714e379b40'
releases = json.loads((root/'go-downloads.json').read_text())
files = [f for r in releases if r['version']=='go1.27.3' for f in r['files']
         if f['filename']=='go1.27.3.linux-amd64.tar.gz']
assert len(files)==1
info = files[0]
assert (info['sha256'], info['size'], info['os'], info['arch']) == (pin, 70588678, 'linux', 'amd64')
with (root/'go.tar.gz').open('rb') as stream:
    assert hashlib.file_digest(stream, 'sha256').hexdigest()==pin
assert (root/'go.tar.gz').stat().st_size==info['size']
(root/'evidence/toolchain-manifest.json').write_text(json.dumps(info, indent=2)+'\n')
print('PASS: official metadata and toolchain archive integrity')
PY_GO_VERIFY
tar --extract --gzip --no-same-owner --file "$GCE_B710_ROOT/go.tar.gz" \
  --directory "$GCE_B710_ROOT/toolchain"
unset GOROOT
export PATH="$GCE_B710_ROOT/toolchain/go/bin:$PATH"
export GOMAXPROCS=2 GOTOOLCHAIN=local GOENV=off GOWORK=off GOEXPERIMENT=''
export GOFLAGS='-mod=readonly -p=2' GOSUMDB=sum.golang.org
hash -r
test "$(command -v go)" = "$GCE_B710_ROOT/toolchain/go/bin/go"
test "$(go env GOVERSION)" = go1.27.3
test "$(go env GOROOT)" = "$GCE_B710_ROOT/toolchain/go"
go version | tee "$GCE_B710_ROOT/evidence/go-version.txt"
git clone --no-hardlinks --no-checkout "$gce_b710_repo" "$GCE_B710_ROOT/source"
git -C "$GCE_B710_ROOT/source" checkout --detach "$GCE_B710_SHA"
cd "$GCE_B710_ROOT/source"
test "$(git rev-parse HEAD)" = "$GCE_B710_SHA"
test -z "$(git status --porcelain)"
python3 scripts/ci/docker_guard.py
go mod verify > "$GCE_B710_ROOT/evidence/modules-verify.log"
```

Toolchain/image provenance и воспроизводимость (все output dirs новые):

```sh
gce_b710_builder="$(python3 -c 'import json; print(json.load(open("scripts/ci/images.lock.json"))["builder"])')"
docker pull --platform linux/amd64 "$gce_b710_builder" > "$GCE_B710_ROOT/evidence/builder-pull.log" 2>&1
docker image inspect "$gce_b710_builder" > "$GCE_B710_ROOT/evidence/builder-image.json"
docker run --rm --network=none --read-only --cap-drop=ALL \
  --security-opt=no-new-privileges --cpus=2 --memory=1g --pids-limit=128 \
  --env GOTOOLCHAIN=local "$gce_b710_builder" go env GOVERSION \
  > "$GCE_B710_ROOT/evidence/builder-go.txt"
test "$(cat "$GCE_B710_ROOT/evidence/builder-go.txt")" = go1.27.3
python3 - <<'PY_BUILDER_VERIFY'
import json, os
from pathlib import Path
root = Path(os.environ['GCE_B710_ROOT'])
pin = json.loads(Path('scripts/ci/images.lock.json').read_text())['builder'].split('@')[1]
image = json.loads((root/'evidence/builder-image.json').read_text())[0]
assert any(ref.split('@')[-1]==pin for ref in image['RepoDigests'])
PY_BUILDER_VERIFY
export GCE_B710_VERSION="dry-run-db1f3df-${GCE_B710_ROOT##*.}"
export GCE_B710_CANDIDATE="$GCE_B710_ROOT/candidate"
gce_b710_image="gocloudengine:$GCE_B710_VERSION"
python3 scripts/ci/release.py --version "$GCE_B710_VERSION" --output "$GCE_B710_CANDIDATE" \
  > "$GCE_B710_ROOT/evidence/release-build.log" 2>&1
# release.py itself compares two builds. A second invocation preserves two
# separate binary hashes and also checks archive reproducibility for this SHA.
python3 scripts/ci/release.py --version "$GCE_B710_VERSION" --output "$GCE_B710_ROOT/repro" \
  > "$GCE_B710_ROOT/evidence/repro-build.log" 2>&1
sha256sum "$GCE_B710_CANDIDATE/app-linux-amd64" "$GCE_B710_ROOT/repro/app-linux-amd64" \
  | tee "$GCE_B710_ROOT/evidence/binary-sha256.txt"
cmp "$GCE_B710_CANDIDATE/app-linux-amd64" "$GCE_B710_ROOT/repro/app-linux-amd64"
cmp "$GCE_B710_CANDIDATE/gocloudengine-$GCE_B710_VERSION-linux-amd64.tar.gz" \
  "$GCE_B710_ROOT/repro/gocloudengine-$GCE_B710_VERSION-linux-amd64.tar.gz"
docker build --platform linux/amd64 --build-arg VERSION="$GCE_B710_VERSION" \
  --build-arg REVISION="$GCE_B710_SHA" --tag "$gce_b710_image" . \
  > "$GCE_B710_ROOT/evidence/image-build.log" 2>&1
python3 scripts/ci/image.py --image "$gce_b710_image" --version "$GCE_B710_VERSION" \
  --binary "$GCE_B710_CANDIDATE/app-linux-amd64" --output "$GCE_B710_CANDIDATE"
python3 test/acceptance/b2_smoke.py --version "$GCE_B710_VERSION" \
  > "$GCE_B710_ROOT/evidence/production-restore.log" 2>&1
```

Smoke использует только новые `gce-b2-test-*` projects, synthetic secrets и
fresh volumes. TLS/readiness/grants, paired metadata/journal/blob restore и
download SHA-256 проверяет существующий b2_smoke.py. Нет production deploy.

Security collection, **оба независимых blocking gates**, manifest и checksums:

```sh
python3 scripts/ci/scan.py --image "$gce_b710_image" --output "$GCE_B710_CANDIDATE/security" --collect-only
gce_b710_runtime_exit=0
python3 scripts/ci/scan.py --output "$GCE_B710_CANDIDATE/security" --check-gate runtime \
  > "$GCE_B710_ROOT/evidence/runtime-gate.log" 2>&1 || gce_b710_runtime_exit=$?
gce_b710_test_exit=0
python3 scripts/ci/scan.py --output "$GCE_B710_CANDIDATE/security" --check-gate test \
  > "$GCE_B710_ROOT/evidence/test-gate.log" 2>&1 || gce_b710_test_exit=$?
printf 'runtime=%s test=%s\n' "$gce_b710_runtime_exit" "$gce_b710_test_exit"
test "$gce_b710_runtime_exit" -eq 0
test "$gce_b710_test_exit" -eq 0
python3 - <<'PY_CANDIDATE_VERIFY'
import hashlib, json, os
from pathlib import Path
out = Path(os.environ['GCE_B710_CANDIDATE'])
build = json.loads((out/'build-info.json').read_text())
runtime = json.loads((out/'runtime.json').read_text())
security = json.loads((out/'security/summary.json').read_text())
assert build['revision']==os.environ['GCE_B710_SHA'] and build['dirty'] is False
assert build['go']=='go1.27.3' and build['repeated_build_equal'] is True
assert build['version']==runtime['version']==os.environ['GCE_B710_VERSION']
assert runtime['binary_equal'] is True and runtime['uid']=='65532:65532'
assert runtime['labels']['org.opencontainers.image.revision']==build['revision']
assert security['completed'] is True
assert all(security['gates'][scope]['status']=='PASS' for scope in ('runtime','test'))
for name in ('go.cdx.json','browser.cdx.json','image.cdx.json','security/modules.cdx.json'):
    bom = json.loads((out/name).read_text())
    assert bom['bomFormat']=='CycloneDX' and bom['components']
# Full module/browser/image coverage was already enforced by scan.py.
manifest = {'revision':build['revision'], 'version':build['version'],
            'binary_sha256':hashlib.sha256((out/'app-linux-amd64').read_bytes()).hexdigest(),
            'image_id':runtime['image_id'], 'runtime_gate':'PASS', 'test_gate':'PASS',
            'publication':False}
(out/'acceptance-manifest.json').write_text(json.dumps(manifest,indent=2)+'\n')
PY_CANDIDATE_VERIFY
docker save --output "$GCE_B710_CANDIDATE/image.tar" "$gce_b710_image"
gzip -n "$GCE_B710_CANDIDATE/image.tar"
cp -a "$GCE_B710_ROOT/evidence" "$GCE_B710_CANDIDATE/evidence"
PYTHONPATH=scripts/ci python3 - <<'PY_CHECKSUMS'
import os
from pathlib import Path
from release import checksums
checksums(Path(os.environ['GCE_B710_CANDIDATE']))
PY_CHECKSUMS
(cd "$GCE_B710_CANDIDATE" && sha256sum -c SHA256SUMS) \
  > "$GCE_B710_ROOT/checksum-verification.log"
test -z "$(git status --porcelain)"
printf 'Candidate evidence: %s\n' "$GCE_B710_CANDIDATE"
```

Exit 2 scanner failure или exit 10 findings останавливают acceptance; collection
exit 0 не считается PASS. Логи сохраняются, HIGH/CRITICAL не исключаются.
Уникальный local image tag не публикуется, системный Go и пользовательские
volumes не меняются. Temp directory и image оставлены для inspection, без prune.
Полный GitHub release workflow всё ещё не будет проверен этим local run:
это честное подтверждение его build/smoke/security шагов на exact SHA, не remote CI.

### Standalone security до merge

Исходный db1f3df: только weekly schedule (default branch) / workflow_dispatch
(workflow должен присутствовать в default). Проверка remote runs вновь
недоступна по DNS. **Локальный PASS не выдаётся за GitHub security run**.

Подготовлен небольшой fix `.github/workflows/security.yml`:

- `pull_request: types: [labeled]`, job только для label **security-audit** и
  same-repository PR. Forks и остальные labels не запускают audit.
- `contents:read`, persist-credentials=false, без secrets/write permissions и
  без pull_request_target. Schedule/manual behavior и оба gates сохранены.
- Checkout именно `pull_request.head.sha`, а не synthetic merge; SHA сверяется
  с git HEAD и сохраняется как `artifacts/security/revision.txt`, используется
  в image revision label. Нельзя засчитать skipped job как security PASS.
- Это позволяет pre-merge validation workflow с feature branch, если PR
  mergeable и repository policies разрешают запуск. [GitHub event contract](https://docs.github.com/en/actions/reference/workflows-and-actions/events-that-trigger-workflows#pull_request).

Patch **не закоммичен/не отправлен**. Он не существует на опубликованном db1f3df;
после отдельного review/commit/push пользователя будет проверяться **новый head
SHA**, не ретроактивный run db1f3df. Не менять main, не создавать tag ради trigger.
На новом reviewed head maintainer может добавить label через UI или GitHub CLI;
если label уже есть, снять/добавить для нового labeled event. Новый push сам по
себе audit не запускает. Нужен human-authenticated CLI, не GITHUB_TOKEN другого
workflow (его labeled event не создаёт новый run).

```sh
set -e
gce_b710_gh_repo=yaretsuo/gocloudengine
gce_b710_reviewed_sha=REPLACE_WITH_NEW_REVIEWED_HEAD_SHA
test "$(gh api "repos/$gce_b710_gh_repo/pulls/1" --jq .head.sha)" = "$gce_b710_reviewed_sha"
# Maintainer: create security-audit label in the repository UI first if absent.
if [ "$(gh api "repos/$gce_b710_gh_repo/issues/1/labels" --jq 'any(.[]; .name=="security-audit")')" = true ]; then
  gh pr edit 1 --repo "$gce_b710_gh_repo" --remove-label security-audit
fi
gh pr edit 1 --repo "$gce_b710_gh_repo" --add-label security-audit
gh api --method GET "repos/$gce_b710_gh_repo/actions/runs" \
  -f head_sha="$gce_b710_reviewed_sha" -f per_page=100 \
  --jq '.workflow_runs[] | select(.path==".github/workflows/security.yml") | {id,event,head_sha,conclusion,html_url}'
# Choose the NEW pull_request run ID for that SHA, then:
gh run watch RUN_ID --repo "$gce_b710_gh_repo" --exit-status
gh run view RUN_ID --repo "$gce_b710_gh_repo" --json headSha,event,conclusion,jobs
gh run download RUN_ID --repo "$gce_b710_gh_repo" --name security-evidence --dir /tmp/NEW_EMPTY_SECURITY_EVIDENCE
```

Требуются SUCCESS audit job, collection и **оба** gate steps; проверить revision.txt
и raw report hashes/SBOM, а не только общий workflow conclusion. До этого
standalone security execution — INCOMPLETE. Agent labels/runs не создавал.

### Rollout, rollback и текущий Git state

B7.9 recovery policy сохранена: writers/workers остановить, paired backup до
rollout. Clean 1–11 →12, clean12 no-op; SQL history не менялась. Для rollback
совместимого приложения на clean12 — previous image без Down/Reset. Dirty,
(-1,true) и неизвестный COMMIT требуют inspection primary/schema или paired
restore в новую recovery цель; auto-force/replay/удаление committed blobs запрещены.
Успешный release dry-run не является production deployment approval.

В B7.10 изменены security workflow, эта секция и ссылка на актуальную acceptance
в README. Прежние B7.9 README/DESIGN edits сохранены. git status ожидает четыре
modified files; diff --check PASS. Git diff --stat записан в итоговом отчёте.
Нет commit/push/merge/tag/release/registry push/deployment. Общий verdict остаётся
**BLOCKED только до standalone GitHub Security audit**. Host candidate results
на db1f3df подтверждены, **локальная A20 acceptance PASS**; opt-in configuration
сохранена для review/final CI. Удалённый release workflow execution не заявлен.

## B7.9 — Final Acceptance Audit

Аудит 2026-11-09: `b7-ci-security`, PR #1, HEAD
**db1f3df7219920675341897c1b8036b850dedd12**. Рабочее дерево исходно чистое.
Локальный `main` и merge-base — `f91a709992a26341af9e12eaf03f8b21da64eb9b`.
Актуальность remote main / branch protection здесь независимо не подтверждена.
Ниже B7.8 и более ранние отчёты — **история**, их BLOCKED/SKIP не заменяют
эту матрицу. Пользователь подтвердил SUCCESS всех пяти jobs текущего CI, включая
PG16/17, Chromium fixtures + real backend E2E, Go race/vet/lint, container,
production/paired restore и dev Compose. Эти тяжёлые проверки не повторялись.

**Вердикт: BLOCKED по незакрытой A20 release acceptance.** Не найден новый
application/security дефект, требующий изменения кода. Не подтверждён полный
release-candidate dry-run текущего SHA; локальный запуск остановлен строгим
toolchain guard. Отдельный security workflow тоже не удалось независимо найти
на GitHub, но локальные gates имеют подтверждённый PASS — это отдельная
неопределённость remote evidence, а не объявленный security FAIL.

### Acceptance matrix

| Критерий | Статус | Основание / предел |
|---|---|---|
| A14: Go unit/race/vet/lint/dependencies/format/fuzz в CI | **PASS** | Пользователь подтвердил CI db1f3df; команды fail on error, bounded jobs. Baseline 406, 0 новых; сохранённый локальный отчёт — 403 известных, 0 новых |
| A14: реальные SQL, PG16/17, schema 12 | **PASS** | Подтверждён CI; integration build tag, required-test inventory, отказ при SQL skip, real transactions |
| A14: детерминированная конкуренция | **PASS** | Existing move/delete, quota/reservations, lost COMMIT, rotation/reuse, TOTP, janitor/FK/outage tests; critical PG17 suite повторяется 3 раза |
| A14: HTTP/CLI/config/lifecycle regressions | **PASS** | Подтверждённые Go/SQL jobs; HEAD/Range/slow client, reader lifetime, multipart/cancel, readiness, CLI subprocess exit codes; повторов нет |
| A14: Chromium fixtures и настоящий backend E2E | **PASS** | Пользователь подтвердил CI; fixture и Go+PG E2E — отдельные steps; прежний B7.8 SKIP закрыт этим запуском |
| A20: package contracts / reader ownership / context | **PASS** | storage/files/httpx/database/maintenance docs соответствуют коду; seek/range и network backend ограничения явные; unused web auth dependency удалена |
| Workflow syntax, privileges, pins | **PASS** | actionlint exit 0; Python CI tests: 29 PASS; read-only permissions, pinned actions/tools/images, no secrets/publish/PR-target |
| Runtime + test/full-module-graph security gates | **PASS по сохранённому scan и подтверждённому запуску** | Формат 2, completed=true, current source fingerprints, все report hashes; пересчитаны оба verdict: 0 HIGH/CRITICAL, 0 reachable |
| Три прежних HIGH / legacy module paths | **PASS** | Полный сохранённый MVS inventory: 93 components; migrate, legacy Docker, pgproto3/v2 и pgx/v4 отсутствуют; scope/report coverage проверены |
| SBOM generation/verification и no exceptions | **PASS** | Новый browser SBOM с проверкой всех vendor SHA-256 и Go full-graph SBOM; coverage совпадает с raw report; exceptions=[]; HIGH/CRITICAL не фильтруются |
| Standalone security workflow на db1f3df | **INCOMPLETE** | Нет доступа к GitHub API; отсутствие запуска не утверждается. Normal CI его не вызывает; способы проверки/запуска ниже |
| Release pipeline: configuration / safe dry-run path | **PASS статически** | Dispatch build-only, fixed commit, reusable CI, official Go, repeated binary build, SBOM/checksums, nonroot equality + TLS/restore, security gates; нет publication |
| Полный release candidate текущего SHA | **INCOMPLETE — merge blocker A20** | Локальный `release.py` exit 1 до сборки: official go1.27.3 required, available go1.27.3-X:nodwarf5. Guard не обходился; GitHub release run не подтверждён |
| Исторические dist candidates | **SKIP как evidence текущего release** | Их build-info: f91a709, dirty=true; нельзя выдавать за db1f3df или успешный remote release run |
| Production deploy / настоящий tag / registry push / GitHub Release | **SKIP — запрещено задачей** | Ничего не создавалось и не публиковалось |
| PR contents / SQL history / Git diff | **PASS для локального main** | 24 SQL файла без изменений; запрещённых artifacts/data/secrets paths, ELF/PE binaries и credential signatures не обнаружено; diff --check PASS |

Security snapshot: Trivy UpdatedAt **2026-11-08T12:51:20Z**, NextUpdate
**2026-11-09T12:51:20Z**, DownloadedAt **2026-11-08T19:32:13Z**. Это timestamp
проверенной базы, а не утверждение отсутствия новых advisories после сканирования.
В audit повторно вычислены verdicts из raw reports, без нового online scan и
без объявления нового Docker preflight. Реальные exit 0 обоих gates подтверждены
пользователем. Reports: `artifacts/b76/security{,-gate}/`; проверочные outputs
этого аудита: ignored `artifacts/b79/`. Доступ к GitHub API из shell дал DNS
`Temporary failure in name resolution`, web fallback тоже не получил run list;
`gh` здесь отсутствует. Нельзя ни приписать неизвестный run, ни назвать его FAIL.

### Проверка workflows и безопасность запуска

- `ci.yml`: PR, main push, workflow_call; 5 jobs с учётом PG16/17 matrix,
  timeouts 15–20m, cancel superseded CI. checkout persist-credentials=false,
  contents:read; forks не получают write token или secrets. Upload evidence 14d,
  только при наличии файлов; основная ошибка не маскируется artifact upload.
- `security.yml`: weekly/manual, read-only, timeout 20m, evidence 30d. Collect-only
  не считается gate PASS. Оба named gates выполняются независимо после успешной
  collection, error 2 / finding 10 блокируют run; ignorefile пуст, exceptions нет.
- `release.yml`: `v*` tag или manual dispatch, **build-only и без secrets**.
  Verify вызывает обычный CI, candidate timeout 25m. Фиксируются event commit,
  metadata/source epoch; два binary builds сравниваются, tar/gzip metadata
  нормализованы. Runtime distroless UID 65532, image/binary equality, production
  smoke и paired restore, затем оба gates и SHA256SUMS. Artifact retention 30d,
  no registry login/push или GitHub Release API. OCI bytes и timestamp/UUID SBOM
  не обещаны побайтно одинаковыми; binary/archive scope описан в release docs.
- Go 1.27.3 в go.mod/setup-go/Docker; immutable builder/runtime/PG/proxy digests
  в images.lock.json. Docker Engine/CLI 29.9.3, Compose 5.7.0, Buildx 0.38.1,
  signed official Ubuntu packages и полный GPG fingerprint. Actions — 4 полных
  commit SHA; инструменты golangci 2.15.0, actionlint 1.7.12, Syft 1.57.0,
  Trivy 0.76.2, govulncheck 1.9.0 и Tailwind 3.4.17 закреплены в lockfiles.
  Python patch/hosted runner OS обновляются; это ограничение environment pinning,
  не заявленная bit-for-bit воспроизводимость всего GitHub runner.

### Точные remote queries и безопасный dry-run

Следующие команды **не выполнялись** этим агентом. Выполнять с уже настроенным
GitHub CLI, не помещая token в command line/log. Сначала проверить SHA и историю:

```sh
set -e
repo=yaretsuo/gocloudengine
expected=db1f3df7219920675341897c1b8036b850dedd12
test "$(gh api "repos/$repo/git/ref/heads/b7-ci-security" --jq .object.sha)" = "$expected"
gh api "repos/$repo/pulls/1" --jq '{head:.head.sha,base:.base.sha,mergeable,mergeable_state}'
gh api --method GET "repos/$repo/actions/runs" -f head_sha="$expected" -f per_page=100 \
  --jq '.workflow_runs[] | {id,path,event,head_sha,status,conclusion,html_url}'
```

Проверять отдельно paths `.github/workflows/security.yml` и
`.github/workflows/release.yml`, точный head_sha, conclusion и все gate steps,
а не только normal CI. Для dispatch GitHub требует workflow в default branch
([официальный контракт](https://docs.github.com/en/actions/how-tos/manage-workflow-runs/manually-run-a-workflow)).
В **локальном main есть только ci.yml**; remote default contents здесь недоступны.
Поэтому перед dispatch нужен этот preflight, затем запуск по reviewed branch:

```sh
default_branch="$(gh api "repos/$repo" --jq .default_branch)"
gh api --method GET "repos/$repo/contents/.github/workflows/security.yml" -f ref="$default_branch" --jq .sha
gh api --method GET "repos/$repo/contents/.github/workflows/release.yml" -f ref="$default_branch" --jq .sha
gh workflow run security.yml --repo "$repo" --ref b7-ci-security
# Здесь остановиться и проверить security run, прежде чем запускать release.
```

Эти два тяжёлых run запускать **последовательно**: дождаться security run до
release dispatch. Выбрать новый run ID из повторного query выше, сверить SHA,
затем `gh run watch RUN_ID --repo "$repo" --exit-status` и `gh run view RUN_ID
--repo "$repo" --json headSha,event,conclusion,jobs`. Получить evidence через
`gh run download RUN_ID --repo "$repo" --name security-evidence --dir /tmp/NEW_EMPTY_DIR`
или `--name release-candidate-$expected`. Проверить оба named gate steps,
build-info revision/dirty=false, binary_equal=true, SBOM files и
`sha256sum -c SHA256SUMS` в candidate directory. Только после security SUCCESS:

```sh
test "$(gh api "repos/$repo/git/ref/heads/b7-ci-security" --jq .object.sha)" = "$expected"
gh workflow run release.yml --repo "$repo" --ref b7-ci-security
```

Дождаться и проверить release run тем же способом. Dispatch **не создаёт tag/release**.

Если default branch ещё не содержит workflow, эти dispatch commands недоступны:
404 не означает найденную уязвимость. Нельзя обходить это production tag,
pull_request_target или write token. Для pre-merge remote validation понадобится
отдельно согласованный opt-in PR trigger в этих build-only workflows; в этом
аудите он не добавлялся. Альтернатива для закрытия A20 до merge — полный local
candidate dry-run на отдельном чистом checkout reviewed SHA, с официальным Go
1.27.3 и Docker: release.py, image.py, b2_smoke.py и оба scan.py gates в том же
порядке, что в release.yml. Уникальные output directory/image tag и временные
Compose projects обязательны; реальные production volumes не нужны.

Безопасная начальная команда local dry-run (без публикации, output должен быть
новым и пустым) в таком clean checkout:

```sh
export GOMAXPROCS=2 GOFLAGS='-mod=readonly -p=2' GOTOOLCHAIN=local
test "$(git rev-parse HEAD)" = db1f3df7219920675341897c1b8036b850dedd12
test -z "$(git status --porcelain)"
test "$(go env GOVERSION)" = go1.27.3
candidate_output="$(mktemp -d /tmp/gce-b79-candidate.XXXXXX)"
python3 scripts/ci/release.py --version dry-run-db1f3df --output "$candidate_output"
(cd "$candidate_output" && sha256sum -c SHA256SUMS)
```

Это проверит binary/archive/SBOM portion, **не весь pipeline**: после неё всё ещё
нужны image/binary equality, итоговый TLS/readiness/restore smoke и gate evidence
для кандидата. Не использовать старые dist files и не обходить toolchain guard
через --allow-dirty. В текущем окружении этот этап заблокирован до сборки.

### Миграции, rollback и содержимое PR

Текущий runner имеет прежние Up/Down/Reset/Version signatures, advisory key,
schema_migrations layout. Реально не использовавшиеся Steps/Force API не добавлены.
Исходные **24 SQL / versions 1–12 побайтно не менялись**. CI PG16/17 включает
upgrade с каждой clean версии 1–11, fresh/reset, clean 12 no-op, dirty/-1,
whole-file rollback, cancellation, concurrent advisory serialization, CLI exits
и wire loss на dirty/SQL/clean COMMIT. Факт исполнения подтверждён CI пользователем.

Rollout требует остановки writers/workers и paired backup B2. При clean 12
предыдущий совместимый binary/image возвращается **без Down/Reset**. При dirty
или неизвестном COMMIT остановить дальнейшие изменения и проверить первичную БД:
persisted `(version,dirty)` и фактические объекты/эффекты соответствующего SQL.
Target dirty не доказывает применение файла: dirty marker и SQL commit — разные
границы. `(-1,true)` нельзя превращать в «пустую схему» или просто clean -1.
Нет универсального безопасного Force/UPDATE для всех этих случаев: нужен
отдельный проверенный repair plan либо paired restore в пустую recovery цель.
Автоматическое повторение SQL, очистка dirty и удаление потенциально committed
blobs запрещены. При resolved clean 12 повторный Up не переисполняет SQL.

Diff `main...db1f3df`: **287 files, +8834/-590**; 285 added/modified paths,
2 удалённых legacy PDF.js bundles. Большая часть paths — официальные PDF.js
resources, покрытые vendor.lock.json; fonts/CMaps и test fixture preview.pdf —
ожидаемые assets, не случайные binaries. Проверены forbidden paths, ELF/PE magic
и credential signatures (GH tokens/AWS keys/private-key headers), совпадений нет;
это ограниченная проверка, не заявление о полном специализированном secret scan.
artifacts/, dist/, bin/, .tools/, data/, secrets/ не tracked. A02 SQL/cleanup,
B3 reservations и B6 durability не переписывались: дополнительные production
изменения ограничены ранее доказанными B7 fixes и документированы в истории.

В B7.9 изменены **только docs/B7_IMPLEMENTATION.md, README.md, docs/DESIGN.md**:
текущий evidence вместо устаревших blocker statements, official-toolchain/manual
dispatch preconditions, explicit dirty/unknown-COMMIT/application rollback policy.
Config/application code/gates не менялись. git diff --check для committed PR и
working documentation PASS; после аудита рабочее дерево ожидаемо содержит эти
три документа. Нет commit/push/merge/tag/release/deployment.

### Что осталось до READY FOR MERGE

1. Закрыть A20: получить **успешный полный release-candidate dry-run db1f3df**
   (или нового reviewed docs-only SHA) на официальном toolchain, с binary/image
   equality, SBOM/checksums и итоговым smoke/security evidence. Пока это
   **INCOMPLETE**, не production defect и не успешно проверенный release pipeline.
2. Уточнить отдельный security workflow run ID/head SHA по remote query. Если его
   нет, запустить безопасным доступным способом выше. Local runtime/test PASS
   сохранён; не объявлять пять normal CI jobs доказательством standalone audit.
3. Перед merge проверить актуальный remote base, PR checks и требуемые repository
   rules; текущий отчёт сравнивает с доступным локальным main. Draft PR сам по
   себе не дефект пакета; перевод в ready/merge выполняет пользователь.

## Историческая сводка B7.8 (не текущий acceptance verdict)

История B7 начата 2026-11-07 на `main` / `f91a709` (B6), с чистого дерева.
Текущее исправление — **B7.8**, ветка **b7-ci-security**,
исходный HEAD **0f89750**, draft PR **#1**. Дерево перед исправлением чистое.
Пользователь подтвердил B7.6 PostgreSQL 16/17, security gates, production/restore
и Compose **PASS локально и в соответствующих CI jobs**. Исторические SKIP
этих проверок ниже не описывают текущую приёмку B7.6.

**B7 остаётся BLOCKED:** CI #17 / run **42526319457** имеет единственный failure
в Chromium fixtures (14/15 PASS, two-tabs refresh FAIL, expired-access-through-app
PASS). Текущий patch — **READY FOR HOST VALIDATION**, browser execution локально
SKIP; B7 completion не заявляется. Меняется только session JS и его regression
покрытие. Migration runner, modules, security gates и Docker pinning не менялись.
Commit/push/merge и публикация не выполнялись.

## B7.8 — refreshing → ready при передаче Web Lock

### Коррекция regression после хостового прогона 15 PASS / 1 ERROR

Хост подтвердил PASS всех 15 существующих Chromium fixtures. Новый regression
не воспроизвёл требуемую гонку: B читала ready, а test ждал отсутствующий
`staleRead`. **Это подтверждённый дефект fixture**, а не новый отказ приложения.

Причина точная: строковый setup `page.evaluate` заканчивался присваиванием
`window.releaseVisibility=()=>{...}`. Completion value всего eval — функция,
даже с завершающей точкой с запятой. Playwright `UtilityScript.evaluate` при
автоопределении вызывает function-valued result. Поэтому release выполнялся
**в самом setup**, снимал hold до начала refresh, и B проходила обычным путём.
Это проверено на коде **фактически установленного pinned Playwright 1.64.1**
в Node VM; браузер для доказательства этого поведения eval не требуется.
Лог: `artifacts/b78-fixture/playwright-evaluate.txt`. Это не browser execution.

Исправление ограничено test fixtures и документацией. Production `session.js`
в этом уточнении **не менялся**: сохранено незакоммиченное исправление B7.8,
описанное ниже. Test-only hooks в production не добавлены.

- Setup теперь явная функция, возвращающая безопасные данные. Gate хранится
  в замыкании `browser_fixture.js`, без window flag, который мог случайно
  сброситься при setup. Начальное состояние явно проверяется до запросов.
- Под настоящим Web Lock adapter возвращает refreshing для session key до
  explicit release. Epoch читается из настоящего storage; shared storage не
  изменяется adapter-ом. До получения lock stale data не внедряется.
- Для release обязательны **held lock и минимум два stale reads**: первое в
  refresh callback, второе при subscribed re-read helper-а `published`.
  Дополнительные storage events могут дать больше чтений; точное число 2
  не требуется. Одновременно обязательны pending outcome, отсутствие logout
  и один refresh. Нельзя заменить это обычным успешным ready-путём.
- Wait ограничен 5s и прекращается также при раннем завершении операции.
  Старая реализация завершается с signin_required после одного stale read,
  поэтому assertion падает без бессмысленного ожидания полного timeout.
  Release раньше этого состояния запрещён самим gate. После release нужны
  оба одинаковых успешных результата, один refresh, одинаковые сохранённые
  sessions и **HTTP 200 при авторизованном запросе каждой вкладки**. Исходный
  access token помечается истёкшим у HTTP fixture и дал бы 401.
- Bounded diagnostics различают `not_reproduced`, `reproduced_waiting`,
  `reproduced_handled`, `reproduced_error`. Выводятся только gate flags/counts,
  разрешённые operation/status/error codes и boolean success, без credentials.
  Успешный regression тоже печатает классификацию handled.
- Native locks, HTTP, logout/account switch/fail-closed tests сохранены.
  Устранение gate не меняет security decisions. Набор остаётся **16 tests**.

Проверки уточнения (предыдущая таблица ниже описывает первый вариант B7.8):

| Проверка | Результат |
|---|---|
| Настоящий pinned Playwright UtilityScript в VM: старый/новый setup | **PASS**, ранний release воспроизведён, исправленный gate остаётся armed |
| Fixture JS regressions | **PASS**, 8 cases ×30 =240, включая авто-вызов setup и guards gate |
| Shipped session.js + тот же gate, что в Chromium fixture | **PASS**, 9 cases ×30 =270; current runner ждёт публикации, negative control со старым HEAD session.js **ожидаемо FAIL** с signin_required |
| Bounded deadline, orphan, logout/account switch/clear, listener/timer cleanup | **PASS**, входят в 9 session JS regressions |
| JS/Python и inline syntax | **PASS** |
| Discovery полного Chromium suite | **PASS**, 16; это не execution |
| Настоящий Chromium: новый regression | **SKIP**, единственная попытка: setsockopt Operation not permitted, SIGTRAP, **Ran 0 tests**, 0.743s |
| Chromium ×30 + ×30 + полный suite после исправления | **SKIP — sandbox запрещает запуск**; прежние хостовые 15 PASS не выдаются за проверку нового gate |
| PostgreSQL / Docker / security / Go reruns | Не запускались: production Go и зависимости в этом уточнении не менялись |
| git diff --check | **PASS** |

Оба Node suite запускались последовательно: **510 cases PASS, 3.756s wall**.
Это не 60 Chromium прогонов.

Verdict уточнения: **READY FOR HOST VALIDATION**. Нужен настоящий Chromium
прогон нового gate; negative control в VM не объявляется Chromium PASS.
**B7 остаётся BLOCKED**, commit/push/merge не выполнялись.

Точные команды для Arch Linux, последовательно, без новых установок:

```sh
cd /home/yaretsuo/gocloudengine
set -e
export GOMAXPROCS=2
export CHROMIUM_PATH=/usr/bin/chromium
node test/acceptance/browser_fixture_test.cjs
node test/acceptance/session_test.cjs
.venv/bin/python - <<'PY'
import importlib.util
from pathlib import Path
import sys
import unittest
spec = importlib.util.spec_from_file_location('b78_gate_repeat', Path('test/acceptance/b5_browser.py'))
module = importlib.util.module_from_spec(spec)
spec.loader.exec_module(module)
for name in ('test_waiting_tab_refreshing_to_ready_after_lock', 'test_two_tabs_refresh_once'):
    suite = unittest.TestSuite(module.B5Browser(name) for _ in range(30))
    result = unittest.TextTestRunner(verbosity=2, failfast=True).run(suite)
    if not result.wasSuccessful():
        sys.exit(1)
PY
.venv/bin/python test/acceptance/b5_browser.py
git diff --check
```

Сначала новый regression ×30, затем прежний two-tabs ×30, затем весь suite 16.
До успеха каждого этапа следующий не выполняется. Весь backend — временный
localhost fixture, реальные профили, БД и пользовательские данные не затрагиваются.

### Причина и границы доказательств

CI зафиксировал ровно один HTTP refresh: первая вкладка записала `refreshing`,
затем `ready`; вторая прочитала `refreshing` и вернула `signin_required`.
В shipped `session.js` такое чтение в `refresh(expected)` выполняется **внутри
callback уже полученного Web Lock**. Ветка `status !== "ready"` немедленно
меняла epoch, отправляла family logout и завершалась отказом. Промежуточный
marker считался окончательным доказательством orphan/неопределённого результата.

**Дефект приложения подтверждён для этой последовательности**. Исходный shipped
код падает с `signin_required` на новом детерминированном regression;
исправленный код проходит. Fixture удерживает native Web Lock до завершения
возвращённого Promise, явного раннего release в нём нет. `app.js` сам marker
не пишет: он вызывает session refresh и при отказе переходит на login.
Это не прежняя ошибка наблюдения глобального `result` и не доказательство
недостаточного timeout.

Граница доказательств: прежняя CI-трасса не содержала lock events и не позволяет
измерить точный порядок IPC Chromium/cache notifications. Задержка видимости
localStorage после lock handoff согласуется с кодом и трассой, но её конкретный
browser-internal механизм локально не воспроизведён. `performance.now()` разных
вкладок не сравнивался. Web Locks обеспечивают исключительное выполнение
callback; приложение не должно приравнивать это к общей транзакции с отдельной
системой уведомлений localStorage. Первичные контракты:
[Web Locks](https://w3c.github.io/web-locks/) и
[Web Storage](https://html.spec.whatwg.org/multipage/webstorage.html).

### Исправление и инварианты

- Повторное чтение после получения `gce.session.v2` Web Lock сохранено.
  Только если оно вернуло `refreshing`, helper ждёт публикации результата,
  сохраняя lock. Подписка на storage events устанавливается **до повторного
  чтения**: опубликованный до подписки ready не теряется. Event payload не
  используется как credentials; каждое событие вызывает проверку storage/epoch.
- Принимается только ready с исходным epoch и изменившимся access token.
  **Нового HTTP refresh нет**, старый refresh token повторно не отправляется.
  Если ready виден сразу при получении lock, прежний быстрый путь остаётся.
  Не добавлены автоматические retries, BroadcastChannel или lock steal.
- Ожидание ограничено существующим `timeout` (**15s по умолчанию**). В deadline
  выполняется последнее чтение: актуальный ready можно принять и при потерянном
  уведомлении. Если исход неизвестен, остаётся fail-closed с invalidation/family
  logout; повторять неопределённую rotation запрещено. После закрытия writer
  tab отказ теперь может наступить после bounded ожидания вместо немедленного.
- Logout/смена epoch/clear во время ожидания завершают его отказом, не возвращая
  credentials другого аккаунта и не перезаписывая его epoch. Logout сам lock не
  ждёт. Listener и timer удаляются при любом завершении.
- Backend auth/reuse detection, `app.js`, migration runner, SQL, security gates,
  Docker pinning и dependencies не менялись.

### Regression и безопасная диагностика

`test/acceptance/session_test.cjs` исполняет **shipped session.js** в Node VM:
FIFO lock queue удерживает callback Promise; HTTP response, видимость storage,
notifications и deadlines управляются barriers. Это unit-модель,
**не замена настоящим Chromium проверкам**. Девять cases проверяют передачу lock
со stale marker, публикацию до подписки, уже видимый ready, потерянное событие,
orphan deadline, logout/account switch/clear и отказ при неизменившихся credentials.
Deadline запускается тестом явно, произвольных sleep нет. Проверяются один
refresh, отсутствие повторной отправки старого token, cleanup listeners/timers.

В `b4_browser.py` добавлен `test_waiting_tab_refreshing_to_ready_after_lock`:
настоящие две вкладки, native locks и localhost HTTP сохранены. Только видимость
marker у второй вкладки удерживается storage adapter до explicit release event.
До release обязателен pending outcome и отсутствие logout; после — оба успешных
одинаковых результата и один refresh. Исходные 15 tests, включая expired-access
HTTP 200, logout, account switch и fail-closed, сохранены; унаследованный B5 suite
теперь содержит **16 fixtures**.

Диагностика содержит bounded per-tab sequence numbers, `lock_requested`,
`lock_acquired`, `lock_callback_done`, `lock_settled`, storage notifications,
allowlisted ready/refreshing, boolean epoch/access comparisons и operation state.
`lock_callback_done` не называется фактическим release: Promise ещё должен быть
обработан lock manager. Нет сравнения часов вкладок, token values, epoch IDs,
personal data, exception bodies или URL query. Assertions о равенстве credentials
не печатают их значения при failure. Production debug logging не добавлено.

### Фактические проверки B7.8

| Проверка | Результат |
|---|---|
| Regression против исходного HEAD session.js | **PASS как negative control**: старый код FAIL с `signin_required`, exit 1; `artifacts/b78/before-regression.log` |
| Shipped session.js deterministic tests | **PASS**, 9 cases ×30 последовательных запусков =270, 1.877s wall; это не 30 Chromium прогонов |
| Fixture completion helper | **PASS**, 6 Node cases |
| Go auth/web tests | **PASS**, `GOMAXPROCS=2 go test -mod=readonly -p 2 ./internal/auth ./internal/web`, package times 1.515s / 0.010s |
| Python AST / JS syntax, включая inline scripts | **PASS** |
| Browser suite discovery | **PASS**, 16 fixtures; discovery не является execution |
| Настоящий Chromium: targeted ×30 + full suite | **SKIP**, targeted startup failed: `setsockopt: Operation not permitted`, SIGTRAP, **Ran 0 tests**, 0.425s. При ошибке записи документа вложенный heredoc ошибочно запустил full suite: тот же startup failure, **0 tests**, 0.439s. Ограничения sandbox не обходились; дальнейших попыток не было |
| PostgreSQL / Docker / security reruns | **SKIP — вне затронутого кода**, прежние подтверждённые PASS не переобъявляются новым запуском |
| git diff --check | **PASS** |

Одна целевая самопроверка: subscribe/re-read, bounded failure, lock lifetime,
epoch guard, отсутствие повторной rotation, удаление listener/timer и redaction.
Главное ограничение — поведение настоящего Chromium на GitHub runner пока не
подтверждено. Нужны host validation и повторный CI; B7 остаётся BLOCKED.

### Точные host-side команды (Arch Linux)

Пакеты глобально не устанавливать; использовать имеющийся pinned virtualenv:

```sh
set -e
export GOMAXPROCS=2
export CHROMIUM_PATH=/usr/bin/chromium
node test/acceptance/session_test.cjs
node test/acceptance/browser_fixture_test.cjs
.venv/bin/python - <<'PY'
import importlib.util
from pathlib import Path
import sys
import unittest
spec = importlib.util.spec_from_file_location('b78_repeat', Path('test/acceptance/b5_browser.py'))
module = importlib.util.module_from_spec(spec)
spec.loader.exec_module(module)
names = ('test_two_tabs_refresh_once', 'test_waiting_tab_refreshing_to_ready_after_lock')
suite = unittest.TestSuite(module.B5Browser(name) for _ in range(30) for name in names)
result = unittest.TextTestRunner(verbosity=2, failfast=True).run(suite)
sys.exit(not result.wasSuccessful())
PY
.venv/bin/python test/acceptance/b5_browser.py
git diff --check
```

Это 30 повторов каждого из двух race tests (60 executions), затем полный suite
16 tests. PostgreSQL/Docker/services и production данные для них не требуются.

## Chromium fixture completion repair после 78b24d2

### Подтверждённая причина ReferenceError и пределы диагноза

В исходном `test_two_expired_access_requests_through_shipped_app` каждая вкладка
создавала `window.result=null` через evaluate, затем только `.then` записывал
`result={status:r.status}`. При rejection completion не фиксировался. Общий
helper ждал `window.result !== null`, затем отдельной командой читал голый
identifier `result`. Но **undefined !== null равно true**: отсутствие переменной
считалось завершением, после чего bare lookup выдавал указанный ReferenceError.
Это воспроизведено детерминированным JavaScript regression, без HTTP mocks,
которые могли бы подменить настоящий browser acceptance.

Два отдельных protocol calls также оставляли окно между успешным ожиданием и
чтением результата. Навигация/reload удаляет globals старого документа; Playwright
wait_for_function способен продолжить ожидание в новом document, где ошибочный
predicate уже true. Fixture HTML на `/login` заново создаёт s/events, **не result**.
В shipped app навигацию вызывают fail-closed refresh failure и epoch/logout
listener. Сам app.js глобальный result не создаёт и не удаляет.

Следовательно, **дефект observation/synchronization fixture подтверждён**.
Однако исходный traceback **не доказывает конкретный navigation event и не
объясняет, почему мог не завершиться refresh**: старый log не содержит этой
трассы, а локальный Chromium не запустился. App/auth дефект по нему не объявлен
и не «исправлялся» предположительно. Если действительно происходит redirect
или возвращается 401, новый test продолжит падать с полезной диагностикой.

### Изменения

- Test-only `browser_fixture.js` устанавливается init script-ом в каждом новом
  fixture document. Он запускает task ровно один раз, сохраняет fulfilled/rejected
  outcome и предоставляет Promise завершения. Python result helper получает
  значение **одним evaluate**, без polling глобального nullable result и
  повторного чтения из потенциально другого document.
- Promise wait ограничен **35s** (прежние 15s lock +15s HTTP budgets с запасом),
  не меняет session timeout. Missing operation, rejection, timeout и потеря
  execution context не превращаются в HTTP success. Новая страница начинает
  с idle; перенос результата старого документа не выполняется.
- App scripts теперь сначала установлены **в обеих вкладках**, обе session
  ready проверены до запросов. Раньше первый запрос запускался до загрузки
  app.js во второй вкладке. Перед release refresh response требуется реальный
  native Web Lock barrier: один held и один pending. Это сохраняет настоящую
  конкуренцию, устраняя зависимость от скорости script injection/runner.
- По-прежнему обязательны **200 в обеих вкладках и ровно один refresh**.
  Дополнительно проверяются два исходных 401, два retry 200, ready state,
  отсутствие неожиданного redirect/JS exception. Hold gate имеет bounded
  timeout и при его истечении возвращает 503, а не самопроизвольный успех.
- Обработчики ошибок и finally освобождают HTTP gate. Playwright останавливается
  и при startup failure. Двухвкладочные, close-tab, account switch, logout,
  timeout/network и fail-closed assertions сохранены; B5 наследует изменения
  автоматически и остаётся набором **15 browser tests**.
- Diagnostics ограничены operation state/id, разрешёнными exception names и
  session codes, HTTP statuses, ready/refreshing/missing state и main-frame
  navigation/close history. URL выводится только как разрешённый fixture host
  и статический route; userinfo, query, fragment и dynamic paths исключены.
  Exception messages, stack/body, access/refresh tokens и localStorage values
  не выводятся. Диагностическое чтение session state выполняется только при
  failure, чтобы не менять нормальный refresh scheduling.

### Реальные проверки

| Проверка | Результат |
|---|---|
| Existing virtualenv | **PASS**, Playwright 1.64.1, greenlet 3.5.6, pyee 14.0.0, typing_extensions 4.16.0 соответствуют requirements.lock; ничего не устанавливалось |
| Node helper regressions | **PASS**, 6 cases ×20 последовательных запусков =120, 1.022s wall суммарно; это unit/VM tests, **не Chromium** |
| Pending promise / absent document / sync & async exception / controlled timeout / secret redaction | **PASS**, timer управляется тестом, произвольных sleep нет |
| Python AST, JS syntax, URL redaction checks | **PASS** |
| B5 suite discovery | **PASS**, ровно 15 tests, без их выполнения |
| Targeted Chromium reproduction | **SKIP функционального исполнения**: setUpClass failed, `setsockopt: Operation not permitted`, SIGTRAP, **Ran 0 tests** (0.695s). Это не functional PASS или воспроизведение app regression |
| Targeted browser ×20, затем полный browser suite | **SKIP локально**, тот же startup blocker; заведомо неработающие запуски не повторялись, sandbox не обходился |
| PostgreSQL/Docker/Go/security повтор | Не запускался: эти компоненты не менялись; подтверждённые пользователем PASS B7.6 сохранены |
| git diff --check | **PASS** |

Evidence — ignored `artifacts/b7-chromium-result/`: исходный launch failure,
helper-tests.log и helper-repeat.json. Изменены только `b4_browser.py`, новые
test-only `browser_fixture.js`/`browser_fixture_test.cjs` и этот документ;
`b5_browser.py`, shipped app.js/session.js и pinned dependencies неизменны.

### Точные host-side команды

Из корня checkout, без глобальной установки packages, последовательно:

```bash
set -e
export GOMAXPROCS=2
node test/acceptance/browser_fixture_test.cjs
.venv/bin/python - <<'PY'
import importlib.util
from pathlib import Path
import sys
import unittest
spec = importlib.util.spec_from_file_location('b5_repeat', Path('test/acceptance/b5_browser.py'))
module = importlib.util.module_from_spec(spec)
spec.loader.exec_module(module)
suite = unittest.TestSuite(module.B5Browser('test_two_expired_access_requests_through_shipped_app') for _ in range(20))
result = unittest.TextTestRunner(verbosity=2, failfast=True).run(suite)
sys.exit(not result.wasSuccessful())
PY
.venv/bin/python test/acceptance/b5_browser.py
```

Используется `/usr/bin/chromium`, либо существующий `CHROMIUM_PATH`; launch
flags не менялись ради обхода среды. На хосте нужны **20/20 targeted и 15/15 full
PASS**, затем новый CI. До этого функциональный успех patch не подтверждён.
Вердикт изменения — **READY FOR CI**; при повторном redirect/rejection считать
test FAIL и разбирать сохранённую трассу, не ослаблять expected 200 или auth.

## B7.6 — PostgreSQL migration runner candidate

**READY FOR HOST VALIDATION. B7 остаётся BLOCKED.** Реализация и узкие локальные
проверки готовы; ниже явно выделены неисполненные PostgreSQL checks и incomplete
security evidence. Это не утверждение полной SQL compatibility или production
readiness. Исходные B7.4/B7.5 отчёты ниже сохранены без переписывания результатов.
Evidence текущего этапа — ignored `artifacts/b76/`.

### Архитектура и использованный контракт

Прямые imports migrate удалены из двух мест. Реально использовались только
`database.Up`, `Down`, `Reset`, `Version`; прежний внутренний `Steps(-1)` теперь
реализован планом одного Down. Force и произвольные Steps в app API/CLI не
использовались и не добавлены. Не воспроизводится registry/plugin API migrate.

- `migration_catalog.go`: валидирует весь embedded каталог до DB mutation,
  numeric order, positive int64 versions, duplicate/missing up/down pairs.
  SQL остаётся opaque body; semicolons/PLpgSQL не парсятся и не переписываются.
- `migrate.go`: state/planning, четыре прежние helper signatures и typed
  `DirtyMigrationError{Version int64}`. Dirty никогда не исправляется автоматически.
  Up идёт до конца каталога, Down выбирает один predecessor, Reset — весь
  обратный план. Каталог может иметь numeric gaps, target берётся из каталога.
- `migration_session.go`: копирует pgx configuration из временно заимствованного
  caller connection, включая search_path/TLS/DialFunc, открывает **своё** pgx
  connection. Shared pool не закрывается. Bootstrap/metadata client budget —
  30s, connect ≤15s, lock wait server-side ≤15s/оставшегося caller deadline;
  после lock server timeout 30s. Lock acquisition synchronous, без detached
  goroutine и без позднего acquire после возврата helper-а.
- Session advisory key сохранён точно, включая CRC32 uint32 overflow и порядок
  schema/table/database; три frozen golden vectors проверены. Lock держится
  через ensure-table, чтение состояния и все file/state transactions.
- Создание таблицы — только при отсутствии, под lock. Формат прежний:
  `schema_migrations(version bigint NOT NULL PRIMARY KEY, dirty boolean NOT NULL)`.
  Existing table не сбрасывается/не пересоздаётся. Состояние записывается
  UPDATE/INSERT с проверкой expected version/dirty; последний successful Down
  удаляет единственную sentinel row, как прежнее nil state. TRUNCATE не нужен.
- Каждый файл: **commit dirty(target) → file transaction commit → commit
  clean(target)**. Явная file transaction сохраняет прежнюю implicit atomicity
  нынешних SQL и делает COMMIT boundary доступным wire tests. Она не включает
  dirty marker. Ошибка любого commit означает stop/unresolved, без retry SQL.
- Graceful cancellation сохранена между файлами: начатый файл и bookkeeping
  завершаются со своими 30s budgets; следующий не запускается. Cancel не
  объявляется доказательством rollback и не обещает мгновенного interrupt.
  Lock wait без caller deadline может занять до 15s, как прежде.
- Explicit unlock/owned close имеют отдельный cleanup budget. Учтён pgx async
  close: IsClosed может предшествовать закрытию socket. При pending cleanup
  runner закрывает **только owned socket** и ждёт CleanupDone boundedly;
  timeout возвращается как ошибка. Нельзя немедленно считать освобождёнными
  server locks при network failure: PostgreSQL освобождает их при disconnect.

### Семантическая совместимость

| Операция/состояние | Старое → новое | Статус |
|---|---|---|
| Fresh Up / clean v1…11 | Оставшийся numeric prefix до 12, прежние SQL | Сохранено в плане; real SQL validation pending |
| Up clean 12 | Успешный no-op без state/data rewrite | Сохранено; regression проверяет xmin и revoked_at |
| Down / Reset | Один файл / все down files, не Drop database | Сохранено; CLI journal guard не изменён |
| Empty state | Version=0,false; Reset no-op; Down error | Сохранено |
| Dirty positive version | Version возвращает v,true; Up/Down/Reset отказывают | Сохранено; error type принадлежит database, tests обновлены только по type/import |
| Failed Up / Down | Persisted version — **target**, dirty=true, SQL file rollback | Сохранено, включая target 11 при failed Down 12 |
| Failed Down 1 | Raw (-1,true) сохраняется | Сохранено; Version теперь возвращает typed error и dirty=true, CLI exit 1 вместо прежнего скрытия dirty |
| Invalid multi-row/zero/negative state | Прежний LIMIT 1/нулевое отображение могли скрыть invalid state | Явный отказ; это hardening невалидного состояния, не его нормализация |
| Lock namespace, session ownership | Тот же bigint key, pinned session через все transactions | Golden unit PASS; SQL serialization pending |
| Caller cancellation/deadline | Stop между файлами, bounded active SQL, context error | Сохранено; metadata/setup дополнительно ограничены client timeout |
| Unknown COMMIT | Dirty/unknown или уже committed clean, без автоматического replay | Сохранено; actual lost-reply tests добавлены |
| Runtime/migration roles, startup | Existing Version без CREATE; serve не мигрирует; B2/B3/A02 guards | Код deployment/guards не менялся; production smoke pending |

Расхождения относятся к запрошенному исправлению dirty -1 и отказу принимать
corrupt state; они не исправляют его автоматически. CLI код не потребовал
изменений: он уже возвращает ошибку Version до печати «no migrations applied».
Новый CLI integration проверяет actual os.Exit mapping и unsupported force.

### Regression coverage и фактическое исполнение

Добавлены unit tests каталога, state machine, cancellation-before-DB, signed
sentinel, immutable historical catalog digest и independent legacy key vectors.
Все 24 SQL дополнительно сравнены побайтно с HEAD. Старые expected versions,
lock deadlines и B6 index migration expectations не подменялись. В прежнем
lifecycle test изменены только внешний error type, frozen legacy key вместо
upstream helper и fixture application_name для ограниченной диагностики.

Новый integration fixture применяет исторический SQL **напрямую**, независимо
от нового planner/state writer, и создаёт legacy state table. Данные включают
users, zero-byte file metadata, refresh rows и active TOTP secret там, где это
позволяет исходная версия. Это полезная независимая prefix fixture, но **не
исполненный one-time comparison с прежним бинарником**; такой comparison pending.

| Сценарий | Test / result |
|---|---|
| Fresh →12, Reset, nil state | TestMigrationRunnerFreshAndReset; **compile PASS / SQL SKIP** |
| Existing clean 1,2,3,4,5,6,7,8,9,10,11,12 →12 | TestMigrationRunnerLegacyVersions, 12 subcases; данные/OTP/session revocation/no-op; **compile PASS / все SQL SKIP** |
| Dirty -1 и 1…12, invalid rows | TestMigrationRunnerDirtyAndInvalidStates; **compile PASS / SQL SKIP** |
| Failed Down 1, raw (-1,true) | TestMigrationRunnerFailedDownSentinel; **compile PASS / SQL SKIP** |
| Failed Up 12 / failed Down 12 | TestMigrationRunnerFileRollback; first DDL must roll back, target dirty preserved; **compile PASS / SQL SKIP** |
| Concurrent Up | TestMigrationRunnerConcurrentSerialization; real relation/advisory barriers, pool/locks checks; **compile PASS / SQL SKIP** |
| Graceful cancel during file 11 | TestMigrationRunnerGracefulCancellation; finish 11, never dispatch 12; **compile PASS / SQL SKIP** |
| Lost replies: dirty, SQL, clean commits | TestMigrationRunnerWireCommitUnknown; existing commitReplyDropConn consumes real server COMMIT/ReadyForQuery, no mocks; **compile PASS / SQL SKIP** |
| Actual CLI clean/dirty/-1/force exit codes | TestMigrationCLIStateCompatibility; isolated PostgreSQL + existing CLI subprocess helper; **compile PASS / SQL SKIP** |
| Existing lifecycle / B6 index / A02 and B4 migrations | Сохранены; tagged compile/vet PASS, **SQL SKIP** |

Все девять новых top-level SQL/CLI tests добавлены в scripts/ci/test.py REQUIRED;
static check подтвердил существование имён. GitHub matrix PG16/17 не менялась.
Конкурентность доказывают PostgreSQL lock barriers, не произвольные sleeps.
Существующий B1 16s test сохранён: он специально проверяет SQL budget > lock budget.

### Dependency graph и security evidence

go.mod: удалены migrate require и более не нужный pgerrcode indirect. Go-jose
исчез из graph, его override удалён. x/net 0.60.0→0.62.0 сохранён. gRPC selector
теперь 1.67.0 из containerd, но **resolved source всегда 1.83.2** благодаря
same-path unversioned replace; прежний version-specific 1.82.0 pin был бы
недостаточен. Новых прямых modules/фиктивных imports/форков нет. Tidy удалил
12 go.sum lines (171→159); checksums не отключались и вручную не подменялись.

| Advisory | Базовый 35fa315 | Candidate |
|---|---|---|
| CVE-2026-41567 | Docker module 28.5.2 HIGH | docker/docker отсутствует в successful go mod graph и diagnostic MVS inventory |
| CVE-2026-42306 | Тот же legacy Docker HIGH | Module path отсутствует, finding отсутствует в diagnostic offline audit |
| CVE-2026-32286 | pgproto3/v2 2.3.3 HIGH | pgproto3/v2, pgx/v4, pgconn отсутствуют |

Это structural removal **трёх исходных findings**, не уже завершённый full
security gate. MVS diagnostic list уменьшился **251→93 dependencies**; migrate,
dktest и legacy paths отсутствуют и в graph, и в свежих binaries. Runtime binary
содержит 15 dependency modules, integration binary — 54, cmd/app integration —55;
fresh import scopes: 15 runtime /55 compiled-test modules. Testcontainers и
поддерживаемые Moby API/client остаются для настоящих integration tests.

Обычный `go list -m -json all` **INCOMPLETE**: в cache нет четырёх .info:
go-spew 1.1.1, go-difflib 1.0.0, genproto/googleapis/rpc
`v0.0.0-20240903143218-8af14fe29dc1`, protobuf 1.34.2. Отдельная попытка из
writable temporary metadata cache, с официальным proxy и включённым sumdb,
также завершилась exit 1: DNS socket operation not permitted. Metadata не
сочинялись, Error fields сохранены в sidecar. `go mod graph` завершается exit 0.

Для advisory diagnostics создан CycloneDX с **всеми 93 selected/effective pairs**,
fresh scope labels и явным INCOMPLETE metadata marker. Он не выдаётся за нормальный
completed scan.py inventory: четыре Error не проходят обычный module_version
guard. Offline Trivy со всей доступной DB (UpdatedAt
`2026-11-07T12:52:01.765289267Z`) и coverage validation всех 93 pairs нашёл
**0 HIGH/CRITICAL**, **CVE-2026-81870 LOW** (otel/sdk 1.44.0) и
**GO-2026-5932 UNKNOWN** (x/crypto 0.58.0). Они видимы, не исключены; source
reachability govulncheck ещё не завершён. Online DB freshness не заявляется.

Full collector завершился **error 2** на Docker Unix socket permission denied;
отдельный --check-gate test также **error 2** из-за отсутствия completed summary.
Повторных Docker попыток/обхода sandbox не было. Diagnostic 0 HIGH **не является
test security gate PASS**. Scanner, source fingerprint validation, policy и
exceptions:[] не менялись; 13 scanner regressions PASS.

### Локальные проверки

| Проверка | PASS / FAIL / SKIP / INCOMPLETE |
|---|---|
| Unit parser/state/key/catalog/cancel | **PASS**, initial package 0.003s |
| internal/database с -race после изменений | **PASS**, финальный package execution 1.011s после cleanup correction |
| Targeted existing CLI process tests | **PASS**, 0.021s; полный socket lifecycle локально не повторялся |
| Tagged integration binaries с -race | **PASS compile only**, финальные integration 2.869s / app 1.216s; TestMain/SQL не выполнялись |
| Tagged vet затронутых packages / runtime build | **PASS**, 0.364s / 1.016s, финальные binaries проверены заново |
| go mod tidy / go mod tidy -diff | **PASS**, diff пуст |
| go mod verify | **PASS**, all modules verified в available cache; не доказательство загрузки всех graph-only sources |
| Lint baseline | **PASS**, 403 оставшихся из 406 known /0 new; три прежних staticcheck findings ушли с wrapper-ом, baseline не расширен |
| Full go mod graph / source & binary absence legacy | **PASS** |
| Нормальный go list -m all | **INCOMPLETE**, missing four metadata / sandbox DNS |
| Full-graph-pair diagnostic SBOM/offline Trivy | **0 HIGH/CRITICAL**, с указанными completeness/freshness ограничениями |
| Completed test security gate / image + govulncheck | **INCOMPLETE**, error 2; не PASS |
| PostgreSQL 16 execution | **SKIP**, Docker denied |
| PostgreSQL 17 execution | **SKIP**, Docker denied |
| Production/dev/backup restore smoke и old/new oracle comparison | **SKIP**, нужен host Docker; существующий CI #15 проверял старый commit |
| git diff --check, 24 SQL byte comparisons, required test names | **PASS** |

Одна целевая self-review проверила dirty targets, exact lock arithmetic,
graceful context handling, CAS state updates и session teardown. Исправлены
проверка signed→uint conversion, client setup deadline и owned pgx async
cleanup fence; baseline/source gates не ослаблялись. Неразрешённый mismatch
валидных dirty/lock semantics не известен; **реальные SQL results пока не
подтверждены**. Это причина host validation, не повод выставить SQL PASS.

### Host validation, rollout и rollback

На хосте с сетью и Docker из checkout этих файлов запускать **последовательно**:

```bash
export GOMAXPROCS=2 GOFLAGS='-mod=readonly -p=2'
unset GOCLOUD_RECOVERY_CHILD B6_SQL_BASELINE
go mod tidy -diff
go mod verify
go list -mod=readonly -m -json all > /tmp/gce-b76-modules-host.json
python3 scripts/ci/docker_guard.py
for major in 16 17; do
  export GOCLOUD_TEST_POSTGRES_IMAGE="$(python3 -c 'import json,sys; print(json.load(open("scripts/ci/images.lock.json"))["postgres"+sys.argv[1]])' "$major")"
  go test -mod=readonly -p 2 -race -tags=integration -count=1 -timeout=8m \
    -run '^(TestMigration.*|TestB6IndexMigrationPreservesExistingRows|TestUploadMigration.*|TestB4MigrationPreservesFactorAndInvalidatesLegacySessions)$' ./test/integration
  go test -mod=readonly -p 2 -race -tags=integration -count=1 -timeout=5m \
    -run '^(TestMigrationCLIStateCompatibility|TestProductionServeRolloutAndWorkerLifecycle)$' ./cmd/app
done
go test -mod=readonly -p 2 ./...
go test -mod=readonly -p 2 -race ./...
go vet -mod=readonly -p 2 ./...
docker build --build-arg VERSION=b76 -t gocloudengine:b76 .
python3 scripts/ci/scan.py --image gocloudengine:b76 --output artifacts/b76/host-security --collect-only
python3 scripts/ci/scan.py --output artifacts/b76/host-security --check-gate runtime
python3 scripts/ci/scan.py --output artifacts/b76/host-security --check-gate test
```

При ошибке не продолжать rollout; оба scope gates должны быть реально проверены,
collection exit 0 не заменяет их. Затем нужны полный PG suite, repeated critical
migration concurrency/wire tests, existing production/dev/paired restore smoke,
one-time old/new comparison и новый CI run. Никакие production volumes не нужны:
suite использует testcontainers, synthetic accounts и temporary schemas.

Rollout — только после этих checks, с остановленными writers/workers и paired
backup по B2/A02. На clean 12 candidate Up — no-op. При clean state вернуть
previous image без Down/Reset и без изменения schema_migrations. При dirty или
unknown остановить deployment; проверить реальный исход либо восстановить paired
backup на отдельной пустой цели. Auto-force/replay запрещены. Будущие SQL,
требующие nontransactional execution, не входят в данный runner contract и
потребуют отдельного решения; текущие 1–12 этого не требуют.

Изменённые файлы B7.6: `go.mod`, `go.sum`, `internal/database/migrate.go`,
`migration_catalog.go`, `migration_session.go`, `migrate_test.go`, `doc.go`,
`test/integration/migrate_lifecycle_test.go`, `migration_runner_test.go`,
`cmd/app/migrate_integration_test.go`, `scripts/ci/test.py`, `docs/DESIGN.md`
и этот документ. Предшествующий B7.4/B7.5 diff тоже остаётся в working tree.
Commit/push/merge не выполнялись. **READY FOR HOST VALIDATION; B7 BLOCKED.**

## B7.5 — feasibility замены golang-migrate

**Рекомендация: GO к отдельной реализации минимального PostgreSQL runner;
NO-GO для немедленного production rollout.** Существующие SQL, таблица состояния,
CLI и lock namespace могут быть сохранены без новой SQL migration. Этот раздел
описывает план, не реализацию. В рабочем дереве не изменены Go sources,
go.mod/go.sum, SQL, CI/security gates, данные и secrets. Три HIGH текущего
приложения по-прежнему открыты. Evidence анализа — ignored `artifacts/b75/`.

### Инвентаризация всех мест зависимости

Прямые Go imports найдены ровно в двух файлах:

| Файл / build constraint | Использование |
|---|---|
| `internal/database/migrate.go`, без tag | migrate core / database.Driver / database/pgx/v5 / source/iofs; NewWithInstance, Up, Steps(-1), Down, Version, Close, GracefulStop, ErrNoChange, ErrNilVersion; wrapper Lock и owned pool |
| `test/integration/migrate_lifecycle_test.go`, `integration` | GenerateAdvisoryLockId и errors.As для migrate.ErrDirty |

В собственном коде нет других imports migrate/dktest/legacy pgx под иными tags.
Явные project constraints — `integration` и `!linux`, также действуют OS filename
suffixes; migrate.go не platform-specific. Нет отдельного tools module, который
можно удалить вместо runtime зависимости. Четыре imports в migration helper
принадлежат одному module migrate/v4, а не независимым driver modules.

Через API `database.Up/Down/Reset/Version` зависят `cmd/app/migrate.go`,
`cmd/app/serve_integration_test.go` и integration files: `harness_test.go`,
`migrate_lifecycle_test.go`, `upload_operations_test.go`, `upload_reconciler_test.go`,
`upload_restore_test.go`, `b4_security_test.go`, `b6_maintenance_test.go`,
`b6_sql_profile_test.go`. Остальные integration tests используют общий harness.
CLI вызывают Makefile, dev/prod Compose, browser E2E и deployment/smoke scripts.
Дополнительно `internal/upload/readiness.go`, B2 grants, `scripts/backup.py`
и `test/acceptance/b7_e2e.py` читают саму таблицу: её формат менять нельзя.

### Существующий contract, восстановленный из кода

- Embed содержит **24 файла**, версии **1–12**, по `.up.sql` и `.down.sql`,
  всего **14 233 bytes**. История включает dollar-quoted PL/pgSQL functions
  и triggers в 8/11. Нельзя делить SQL по `;`. В просмотренных файлах нет
  transaction-control commands верхнего уровня, VACUUM или CONCURRENTLY;
  каталог с SHA-256 каждого файла сохранён в evidence, production SQL не менялся.
- `schema_migrations(version bigint NOT NULL PRIMARY KEY, dirty boolean NOT NULL)`
  создаётся driver-ом в `current_schema()` под advisory lock. Состояние обычно
  **одна строка**, не история; пустая таблица означает nil version. PK не
  запрещает несколько разных versions: это invalid state, не штатная история.
  Публичный `database.Version` отображает nil version как `(0,false,nil)`;
  строка `(0,false)` не равнозначна пустой таблице для текущего Up.
- Up применяет оставшийся префикс до 12; повторный Up на 12 — успешный no-op.
  Down откатывает **один** файл; Reset вызывает полный Down, не Drop всей БД.
  Reset пустой базы — no-op, Down пустой базы возвращает ошибку. Version
  существующей таблицы работает без CREATE privileges; при её отсутствии
  текущий driver пытается создать её даже для команды version.
- Каждая migration проходит три независимые фазы: **commit dirty(target)** →
  **выполнение файла** → **commit clean(target)**. SetVersion делает отдельную
  transaction с TRUNCATE/INSERT; это обычная внутренняя запись состояния, не
  разрешение сбросить таблицу при переходе на другой runner. Dirty-target для
  Up v→v+1 равен v+1, для Down v→v-1 равен v-1; Down 1 использует sentinel **-1**.
- `MultiStatementEnabled=false`: файл передаётся целиком в один pgx Exec без
  parameters, использующий simple query protocol. По
  [PostgreSQL 17 protocol contract](https://www.postgresql.org/docs/17/protocol-flow.html#PROTOCOL-FLOW-MULTI-STATEMENT)
  такой multi-statement Query выполняется в одной implicit transaction, если
  SQL сам не меняет transaction boundaries. Поэтому текущие файлы атомарны
  относительно обычной SQL ошибки, но dirty bookkeeping **не входит** в эту
  transaction. Crash после SQL commit и до clean commit оставляет dirty при
  уже выполненном DDL/DML. Неопределённый COMMIT нельзя трактовать как rollback.
- Lock — **session-level pg_advisory_lock(bigint)** на pinned connection,
  удерживаемый через все три фазы и весь вызов Up/Down/Reset. Key: CRC32 IEEE
  строки `schema + NUL + table + NUL + database`, умноженный на **1486364155**
  с **uint32 overflow**, затем расширенный как положительный bigint.
  Изменение порядка/соли или замена на transaction lock сломает сериализацию
  со старым бинарником. Driver также кратко берёт этот lock при ensure-table.
- `cloneMigrationDB` заимствует pgx config caller pool, включая search_path/TLS,
  создаёт отдельный owned pool; общий `*sql.DB` никогда не закрывается helper-ом.
  Lock wait ограничен server statement_timeout **min(15s, deadline remaining)**;
  после lock установлен SQL budget **30s**, плюс driver client timeout на файл.
  Обход старого non-joining LockTimeout goroutine — MaxInt64 timer. Cancel
  запрашивает graceful stop между файлами; активный SQL использует отдельный
  bounded context и не обещает немедленного прерывания по caller cancellation.
  CLI имеет context 5 минут; migrate CLI отдельно не подключает SIGTERM к нему.

### Startup, deployment и уже развёрнутые schemas

`app serve` **не применяет миграции**. Dev Compose: healthy DB → migrate up → app.
Production: healthy DB → db-bootstrap roles → migrate под migration DSN →
db-grants → app с runtime DSN. Runtime роль без DDL сохраняется; новой роли,
extension или внешнего CLI для собственного runner не нужно. При UploadEnabled
startup проверяет clean schema 12/primary до создания pipeline/reconciler.
Production readiness проверяет тот же state даже при выключенном upload gate;
в dev с выключенным gate отдельная schema readiness не включается.
Backup допускается только при `12:false`, после остановки writers/workers;
изменение runner не должно обходить этот или A02 rollback guard.

| Уже сохранённое состояние | Необходимое поведение нового runner |
|---|---|
| Таблица отсутствует / пуста | Под старым lock безопасно создать/использовать её, Up с 1; не записывать artificial version 0 и не трогать чужие schemas |
| Clean 1–4 | Применить только v+1…12, сохранив users/files/folders/shares; это не разрешение запускать современный app до завершения upgrade |
| Clean 5–6 | Сохранить активные TOTP secrets при split v6; v11 по-прежнему сбрасывает pending ceremonies и отзывает legacy sessions ровно один раз |
| Clean 7–9 | Сохранить legacy files и A02 journal; v10 должен консервативно заполнить reservations, не удаляя blobs/pending operations |
| Clean 10–11 | Сохранить reservations/auth invariants; выполнить оставшиеся неизменённые SQL, включая v12 indexes |
| Clean 12 | Up без DDL/DML прикладных данных; замена только бинарника, backfill/state conversion не нужны |
| Dirty любой версии, включая -1 | Up/Down/Reset отказывают до SQL, без auto-force, auto-clean, повторного выполнения или удаления journal |
| Частичный/неизвестный результат DDL/COMMIT | Сохранить dirty/unknown, остановить deployment; operator проверяет фактическую схему и данные либо восстанавливает согласованный backup |
| Несколько строк, неизвестная/недопустимая version, missing catalog entry | Fail closed; не выбирать произвольную строку и не «исправлять» её автоматически |

Особый compatibility edge: upstream SetVersion сохраняет `(-1,true)` при
failed Down 1, а migrate.Version проверяет NilVersion раньше dirty и возвращает
ErrNilVersion. Наш wrapper затем сообщает `(0,false,nil)`. Up/Down при этом
проверяют raw dirty и отказывают. Это подтверждено **чтением кода**, не новым SQL
repro. Новый runner должен сохранять raw signed state и не маскировать dirty:
рекомендуется явная typed error для Version этого sentinel, чтобы CLI не печатал
«no migrations applied». Это документированное ужесточение edge case, требующее
отдельного regression; обычный Version(1…12) и его сигнатура остаются прежними.

Clean marker сам по себе не доказывает, что схему не меняли вручную: checksums
в таблице сейчас нет. Не вводить при замене автоматический schema repair.
Для dirty target нельзя вывести по номеру, была ли SQL phase выполнена полностью:
обычный rollback файла, crash и потеря COMMIT reply могут выглядеть одинаково.
Нельзя повторять миграции с данными/TOTP/session revocation на основании догадки.

### Сравнение вариантов

Исследованы официальные tagged sources, а не предполагаемые версии:
[Goose v3.29.0 go.mod](https://github.com/pressly/goose/blob/v3.29.0/go.mod) и
[Tern v2.4.3 go.mod](https://github.com/jackc/tern/blob/v2.4.3/go.mod).
Go 1.26 / 1.25 совместимы с нашим toolchain 1.27.3; pgx остаётся major v5.
Их прямые manifests не требуют трёх affected modules. **Полный resolved graph
и vulnerability gate этих кандидатов не выполнены**: отсутствие прямой строки
не доказывает отсутствие транзитивной зависимости или других HIGH.

| Подход | Совместимость и стоимость | Вывод |
|---|---|---|
| Goose library, custom store | [Store extension](https://pressly.github.io/goose/documentation/custom-store/) позволяет адаптацию, но default history table/SQL annotations не совпадают. Нужны сохранение one-row dirty contract, старого lock, загрузка paired SQL как Go migrations без редактирования истории. go.mod включает SQL/cloud/SQLite drivers и новые Moby/telemetry versions: заметно расширяет scope обновлений. | Поддерживаемый вариант, но не drop-in; **NO-GO для минимальной B7 замены сейчас**, ориентировочно 8–12 engineer-days с проверками |
| Tern library | [Migration API](https://github.com/jackc/tern/blob/v2.4.3/migrate/migrate.go) позволяет программно задать UpSQL/DownSQL. Default state — version int4 с начальной 0, без dirty; lock constant 9628173550095224 не совпадает со старым. Нужен внешний compatibility protocol; просто назвать таблицу schema_migrations нельзя. | Graph уже, чем Goose, но state/locking adapter сложен; ориентир 7–10 engineer-days, **не рекомендуется** при нынешних ограничениях |
| Минимальный собственный PostgreSQL runner | Только текущий pgx/v5 + stdlib, один dialect, четыре существующих helper API, прежние SQL и one-row table. Не нужен SQL parser или универсальный plugin framework. Responsibility за crash/dirty/lock semantics переходит проекту. | **Рекомендуется GO к реализации**, 3–5 дней реализации/узких тестов + 2–3 дня SQL fault/regression/review, суммарно **5–8 engineer-days** |

Оценки предполагают разработчика, знакомого с B1/A02, доступные PG16/17/Docker
и отсутствие новых protocol requirements. Это оценка работ, не обещание срока.
Собственный runner предпочтительнее именно для PostgreSQL-only scope и frozen
state contract; расширять его до универсальной migration library не нужно.

### Удалит ли это три HIGH: проведённый эксперимент

Во **временном `/tmp/gce-b75-graph-*`**, с копиями только go.mod/go.sum,
удалён один require migrate. Никакой replacement runner/stub не написан;
реальные integration tests и dependency graph рабочего дерева не менялись.
`go mod graph` завершился **exit 0**, **405 edges**, без migrate, dktest,
legacy Docker, pgx/v4, pgconn и pgproto3/v2. Таким образом, в текущем графе
другого сохраняющего их dependency path не найдено: удаление всех imports
и require migrate действительно устраняет источники **всех трёх исходных HIGH**.

Ограничения доказательства существенны:

- Это **metadata projection**, не собираемое приложение: настоящий код пока
  импортирует migrate. Финальное удаление требует runner и обновления двух
  import sites, затем tidy с сохранением всех integration tests.
- Диагностический `go list -m -e -json all` показывает уменьшение **251 → 94**
  dependencies (157 removed), но обычный `go list -m all` завершается exit 1:
  offline cache не содержит release metadata пяти пониженных versions:
  go-spew 1.1.1, go-difflib 1.0.0, genproto/googleapis/rpc
  `v0.0.0-20240903143218-8af14fe29dc1`, grpc 1.67.0, protobuf 1.34.2.
  Не подделывались cache metadata и не подавлялись Error fields ради SBOM PASS.
- Особо важен gRPC: требование `containerd/errdefs/pkg@0.3.0` остаётся и
  выбирает **1.67.0** вместо selected 1.82.0 / resolved **1.83.2**.
  Version-specific replace B7.3 для 1.82.0 перестаёт совпадать. Нельзя принять
  такое downgrade без нового audit. В реализации нужно пересмотреть только
  реально остающиеся graph-only pins: при необходимости same-path official
  unversioned replace на проверенную patched version, с checksum verification;
  unused overrides удалить после проверки. Не делать cross-path replace.
- Ни 94, ни отсутствие старых CVE не означают нулевые HIGH в будущем полном
  графе. Candidate libraries могут добавить новые paths. Требуются успешные
  обычные go list/tidy/verify, actual binaries, полный SBOM и оба security gates.

В **настоящем** go.mod/go.sum всё ещё 251 dependency и три HIGH B7.4; security
gate не менялся. Предварительный GO относится к выполнимости решения, не к
уже выполненной remediation или release acceptance.

### Конкретный план реализации собственного runner

1. Зафиксировать contract tests и one-time comparison с app из commit 35fa315
   на isolated PG16/17, с синтетическими данными в clean 1…12/dirty states.
   Сохранить ожидаемые state/catalog/data fingerprints, не production dumps.
   Старый бинарник — временный oracle этого сравнения, **не новая постоянная
   test dependency/embedded fixture**, возвращающая migrate в проект.
2. В `internal/database/migrate.go` сохранить Up/Down/Reset/Version signatures.
   Заменить migrate/driver wrappers внутренним synchronous runner. Catalog
   helper (`migration_catalog.go`, если нужен) читает embed, сортирует numeric
   versions, проверяет duplicate/missing pairs и диапазон до DB mutation.
   История SQL и schema version 12 остаются без изменений.
3. Использовать один **owned, pinned pgx connection**, с config исходного
   caller pool; сохранить search_path/TLS, не закрывать общий pool. Определить
   current database/schema, quote identifiers через pgx, взять **точно старый
   session lock** до ensure-table, чтения и изменения состояния. Lock query
   synchronous, ctx/server budgets, без оставленной acquire goroutine.
   Unlock/close — bounded, после завершения всех запросов; uncertain session
   закрывать, не возвращать в pool и не считать lock освобождённым мгновенно.
4. Сохранить три фазы dirty → file transaction → clean. Для нынешних файлов
   допустима явная per-file transaction с целым SQL body: она сохраняет
   атомарность и позволяет wire COMMIT fault tests. Не включать dirty marker
   в ту же transaction: при rollback он обязан остаться. Не оборачивать весь
   upgrade в одну transaction. State updates под lock могут использовать
   проверенный UPDATE/INSERT/DELETE вместо TRUNCATE; пустое состояние после
   успешного Down 1 остаётся пустым, без сброса/пересоздания existing table.
5. Сохранить graceful cancellation между файлами и bounded active-file SQL;
   не добавлять обещание instant cancellation. После cancel не запускать
   следующий файл, завершение текущего/clean bookkeeping ограничить timeout,
   возвратить context error. На SQL/IO/COMMIT error — stop, dirty/unknown,
   без automatic retry или force. Новую policy немедленного interrupt+dirty
   в этот переход не включать без отдельного согласования semantics.
6. Ввести `database.DirtyMigrationError` с signed Version, сохранив errors.As,
   context errors, полезные pgconn errors и CLI nonzero exits. Не логировать
   DSN/secrets/параметры. В `cmd/app/migrate.go` учесть dirty sentinel для version;
   GuardUploadRollback и четыре CLI команды сохранить. Новый force API не нужен.
7. В `test/integration/migrate_lifecycle_test.go` убрать оба external imports:
   ErrDirty заменить новым database type, lock helper — независимыми golden
   vectors. Новый `migration_runner_test.go` добавляет cases ниже, без удаления
   существующих tests. При необходимости вынести тестовые pgwire fault helpers,
   сохранив настоящие transactions; не возвращать upstream module ради oracle.
8. Только затем убрать migrate require, выполнить tidy/verify, проверить
   ограниченный dependency diff и gRPC pin issue. Обновить `go.mod/go.sum`,
   `internal/database/doc.go`, migration раздел `docs/DESIGN.md` и этот отчёт.
   В `scripts/ci/test.py` включить новые обязательные migration test names;
   существующая PG16/17 matrix достаточна, security gates без изменений.

### Обязательная acceptance matrix PostgreSQL 16 и 17

В обоих major, последовательно, isolated containers/schemas, GOMAXPROCS=2,
Go -p 2; никакой пользовательской БД или volumes. Порядок concurrency задают
advisory/table barriers и pg_stat_activity, не произвольный sleep.

| Набор | Проверки / существующее покрытие |
|---|---|
| Catalog/unit | 24 SQL hashes неизменны; numeric order, missing/duplicate pair, names/version overflow; dollar quotes/embedded semicolons не делятся |
| Legacy clean 1…12 | Upgrade с каждой версии, populated fixtures; нет повторных 6/10/11 data transformations; schema/data сравнить с frozen oracle; повторный Up на 12 без side effects |
| Dirty/invalid | Каждая dirty 1…12, -1 dirty, row 0, multi-row, unknown version; никакой SQL mutation при отказе; Version/CLI не скрывают dirty; partial schema без auto-repair |
| Directions | Down ровно один, Reset только disposable DB, empty-state distinctions; Down/Up 12↔11 и dirty target при failed Down; CLI guard отказывает при непустом journal |
| Real SQL/rollback | Сбой после первого DDL в файле откатывает **весь файл**, dirty остаётся; trigger/function 8/11, duplicate/index 12 failures; reuse TestMigrationSQLFailureDirtyAndResources |
| Crash/unknown COMMIT | Kill до/после dirty commit, внутри file transaction, после SQL commit перед clean, после clean commit; настоящий pgwire lost reply на commits, как commitReplyDropConn; отсутствие автоматического SQL replay |
| Concurrency | Два runner одновременно; legacy/new lock compatibility в one-time comparison; разные search_path schemas; initialization race; нет позднего захвата lock после timeout |
| Lifetimes/timeouts | Сохранить TestMigrationLockDeadlineCannotAcquireLater, TestMigrationSQLCanOutlastAdvisoryLockBudget, TestMigrationHelpersPreserveCallerDB; cancellation до lock/при ожидании/между файлами, SQL timeout, backend termination, caller pool жив, connection/goroutine leaks отсутствуют |
| Permissions/startup | Реальная B2 migration role без superuser выполняет DDL, runtime не может; Version existing table не требует CREATE; serve/readiness не мигрируют и отвергают dirty/not-12/replica |
| Cross-package data | Сохранить TestUploadMigrationPreservesLegacyFiles, TestB4MigrationPreservesFactorAndInvalidatesLegacySessions, TestB6IndexMigrationPreservesExistingRows, TestUploadMigrationDownUpOnDisposableSchema; upload/journal/reservations/blobs не теряются |
| Deploy/backup | Dev smoke, production TLS/readiness/grants, paired backup/restore на clean 12 с metadata+journal+blob SHA-256; normal migration job failure не запускает app |
| Full gates | Unit/race/vet, lint baseline 0 new (known debt может уменьшиться), PG suite обоих major и repeated critical cases; verify/tidy, full graph/SBOM/runtime+test security gates и CI confirmation |

Golden lock vectors получены запуском **нынешней upstream функции**, не только
переписанной формулы: `(app_test,public,schema_migrations) → 3950740837`,
`(gocloud_integration,public,schema_migrations) → 2901289567`,
`(gocloud_integration,recovery_fixture,schema_migrations) → 3289079241`.
SQL integration должен подтвердить, что new session действительно блокируется
на том же bigint lock, а не только совпадение локальной арифметики.

### Rollout, rollback и GO/NO-GO conditions

До rollout: full candidate gates PASS, backup drill и one-time legacy comparison,
app image pinned, writers/workers остановлены по A02/B2. Начать с чистой schema 12:
меняется только runner binary, Up должен быть no-op. Затем отдельно принять
upgrade путей 1…11 с неизменённой историей. Совместимость lock не отменяет
stop-the-world требования для старых writers при переходе через 8/10/11.

Rollback при clean state — вернуть предыдущий app image, оставить таблицу и SQL
как есть. App 35fa315 понимает schema 12; его возврат не требует Down/Reset.
При dirty/unknown — **не запускать Down/Reset/force и не обнулять таблицу**;
остановить rollout, проверить исход file/state phases либо восстановить paired
DB/storage backup на отдельную пустую цель. Номер dirty-target сам по себе
не подсказывает безопасное исправление. Старые бинарники до schema 12 не являются
допустимым rollback target после необратимых auth/reservation upgrades.

GO к реализации ограниченного runner обоснован двумя import sites, малым
PostgreSQL-only каталогом и удалением единственного carrier из graph projection.
Остаются высокие риски неверной обработки dirty/COMMIT/locks; их снижают frozen
comparison и настоящая PG matrix. **NO-GO для deployment**, пока не закрыты
отрицательный sentinel, gRPC downgrade/pins, clean/dirty matrix, full security
gates и CI. Никаких CVE exceptions или обещаний production readiness не добавлено.

### Что проверено именно в B7.5

| Проверка | Результат |
|---|---|
| Source/tag/caller inventory, current driver/core code review | **PASS**, два import sites, contract выше |
| Embed catalog и SHA inventory | **PASS**, 24 файла / 14 233 bytes; история не менялась |
| Legacy advisory key probe | **PASS**, три golden vectors, без PostgreSQL/network |
| Temporary require-removal graph | **PASS structural experiment**, go mod graph exit 0; все три affected paths отсутствуют |
| Обычный go list -m all projection | **INCOMPLETE / exit 1**, пять metadata отсутствуют offline; это не готовый candidate graph/SBOM gate |
| Goose/Tern tagged manifests и API | **PASS research**, **SKIP complete graph/security/compatibility execution** |
| Новая реализация, PG16/17 candidate tests, runtime/security gates | **SKIP**, runner намеренно не реализован; Docker/network ограничения B7.4 не обходились и повторные прогоны не запускались |
| Actual Go source/module/SQL changes | **Нет**; сохранён B7.4, добавлен только этот analysis |
| git diff --check | **PASS** |

Финальное решение feasibility: **GO к реализации собственного runner в указанном
scope; NO-GO к релизу сейчас. B7 остаётся BLOCKED**, три HIGH реального графа
ещё не устранены. B7.4 ниже — предыдущий результат, его вывод о неготовой
замене теперь дополнен конкретным планом, а не заменён ложным security PASS.

## B7.4 — три оставшихся Go HIGH: результат исследования

**Устранено 0 из 3.** Обновлён полный MVS/import/binary inventory и повторён
offline audit, без фильтров, allowlist и изменений security gate. Исходное
дерево было чистым. Единственный tracked change B7.4 — этот документ;
результаты команд и SBOM сохранены в ignored `artifacts/b74/`.

### Точные dependency paths и реально используемый код

`go mod graph` и `go list -mod=readonly -m -json all` показывают **251 dependency
module**. Есть короткие прямые пути через требования самого migrate:

```text
GoCloudEngine → migrate/v4@v4.20.1 → docker/docker@v28.5.2+incompatible
GoCloudEngine → migrate/v4@v4.20.1 → pgproto3/v2@v2.3.3
```

Это не только побочный эффект dktest/pgx: в
[официальном go.mod migrate v4.20.1](https://github.com/golang-migrate/migrate/blob/v4.20.1/go.mod)
Docker и pgproto3/v2 явно перечислены как indirect requirements.
Исходный tag соответствует cached origin commit
`504568a3cbd23b8754760f55a3d89aec1b0c4963`.
Причины этих требований видны в исходниках/манифестах upstream:

- Docker: migrate → `dktest@v0.4.6` → `docker/docker@v28.3.3+incompatible`;
  MVS выбирает более высокий **v28.5.2** из migrate. Dktest реально импортирует
  legacy SDK `client`, `api/types/*`, `pkg/jsonmessage`; его используют upstream
  driver tests. [Dktest go.mod](https://github.com/dhui/dktest/blob/v0.4.6/go.mod).
- PostgreSQL: migrate → `pgx/v4@v4.18.2` → `pgproto3/v2@v2.3.3`;
  также migrate → `pgconn@v1.14.3` → тот же pgproto3/v2.
  Это optional legacy migration driver, а не используемый GoCloudEngine pgx/v5.
  [Pgx v4.18.2](https://github.com/jackc/pgx/blob/v4.18.2/go.mod),
  [pgconn v1.14.3](https://github.com/jackc/pgconn/blob/v1.14.3/go.mod).

Длинные цепочки выше подтверждены upstream manifests; pruned `go mod graph`
текущего main module содержит прямые migrate → affected module edges, не обязан
раскрывать go.mod каждого graph-only leaf. Scanner по-прежнему использует весь
выбранный `go list -m all`, а не только imports или вручную сокращённый список.

В проекте импортируются migrate core, database, **database/pgx/v5** и source/iofs;
integration lifecycle tests также используют migrate types и advisory lock ID.
GoCloudEngine уже использует pgx/v5: повторная замена driver import здесь ничего
не исправит. Подпакеты pgx/v5/iofs принадлежат модулю migrate/v4, поэтому их
импорт сохраняет upstream requirements. Imports dktest, legacy Docker SDK,
pgx/v4 и pgproto3/v2 в собственных Go sources, в том числе integration tags,
отсутствуют. Fresh `go list -deps -test -tags=integration ./...` это подтверждает.

Построены новые binaries, затем выполнен `go version -m`: runtime содержит
**17** linked dependencies, integration test binary — **56**, cmd/app integration
binary — **57**. Ни один из четырёх legacy modules в них не присутствует.
Это доказательство отсутствия compiled reachability в этих сборках, **не
разрешение игнорировать full-graph findings**. Риски upstream tests/tools,
добавления legacy driver и отдельного Docker daemon остаются самостоятельными.

### Доступность исправлений и почему go.mod не изменён

Проверены [официальные releases migrate](https://github.com/golang-migrate/migrate/releases),
[его master go.mod](https://github.com/golang-migrate/migrate/blob/master/go.mod),
[releases dktest](https://github.com/dhui/dktest/releases) и его master go.mod.
Последние подтверждённые releases — уже выбранные **4.20.1 / 0.4.6**;
master по-прежнему содержит legacy requirements. Более нового официального
совместимого release с нужным удалением не обнаружено. CLI-запросы к Go proxy
из sandbox дополнительно блокируются DNS; новые release bytes не получены и
не объявляются проверенными.

| CVE | До B7.4 | После B7.4 / официальный fix |
|---|---|---|
| [CVE-2026-41567](https://github.com/moby/moby/security/advisories/GHSA-x86f-5xw2-fm2r) | Docker v28.5.2, HIGH | **HIGH остаётся**. Legacy daemon path: patched version отсутствует; исправленный другой module path — moby/moby/v2 >=2.0.0-beta.14. Engine fix >=29.5.1 не меняет Go module graph. |
| [CVE-2026-42306](https://github.com/moby/moby/security/advisories/GHSA-rg2x-37c3-w2rh) | Docker v28.5.2, HIGH | **HIGH остаётся**. Те же несовместимые paths; container-controlled bind-mount race при Docker copy остаётся отдельным host risk. |
| [CVE-2026-32286 / GO-2026-4518](https://pkg.go.dev/vuln/GO-2026-4518) | pgproto3/v2 v2.3.3, HIGH | **HIGH остаётся**. Advisory: все v2 versions, known fix отсутствует; malicious PostgreSQL DataRow может вызвать panic. Репозиторий pgproto3 архивирован. |

Обновление одного dktest/pgx не уберёт явные requirements migrate. Удаление
строк из root go.sum не удаляет модули из MVS; root tidy уже не предлагает
изменений. Cross-path replace на moby/v2 либо pgx/v5/pgproto3 не является
совместимым security fix. Исключения, подмена версии, vendor/fork с вырезанным
go.mod или перенос зависимости в отдельный неаудируемый module не применялись.

Проверена возможность замены migration library: готового drop-in решения с
нынешним контрактом не найдено. Например, [Goose SQL format](https://pressly.github.io/goose/documentation/annotations/)
использует другой формат up/down; замена требует адаптера и проверки сохранения
`schema_migrations(version,dirty)`, advisory lock namespace, dirty failure,
timeouts/cancellation, Up/Down/Reset/Version и владения pool. Эти гарантии уже
покрыты настоящими migration lifecycle tests; менять engine, не выполнив их
на PostgreSQL, нельзя считать доказанно безопасной remediation.

Предпочтительный следующий шаг: официальный migrate release с выделением
optional legacy drivers и upstream test harness в отдельные модули либо иным
полным удалением этих requirements. Если ждать нельзя — отдельная ограниченная
замена migration adapter с прежним public API и schema 12, сравнительным
PG16/17 прогоном clean install, existing/dirty schemas, up/down, lock deadlines,
shutdown и backup/restore. Её собственный полный graph также должен пройти audit;
никаких обещаний заранее безопасного нового graph или автоматической
совместимости другой migration library нет.

### Фактические проверки B7.4

Команды выполнялись последовательно с `GOMAXPROCS=2`, Go `-p 2` и writable
GOCACHE. `go.mod`, `go.sum` и все Go sources **побайтно не изменены**.
Повторный `go mod graph` совпал побайтно с исходным; исчезновение findings
из графа не заявляется. Целевая самопроверка сверила coverage, непустые binary
inventories и разграничение offline FAIL с незавершённым full gate.

| Проверка | Результат |
|---|---|
| `go mod verify` | **PASS**, all modules verified |
| `GOPROXY=off go mod tidy -diff` | **PASS**, diff пуст |
| Fresh MVS/import inventory, full CycloneDX SBOM | **PASS**, 251 modules; scope labels не исключают graph-only dependencies |
| Fresh runtime/integration binary inventories | **PASS**, legacy modules отсутствуют; runtime build 14.189s, integration compile 1.016s / 0.966s |
| Targeted CLI tests (`internal/database`, `cmd/app`) | **PASS**, cmd/app 0.029s; internal/database — no test files |
| `go vet -mod=readonly -p 2 -tags=integration ./internal/database ./cmd/app ./test/integration` | **PASS** |
| Scanner regressions | **PASS**, 13 tests, 0.018s; graph-only HIGH по-прежнему блокирует |
| Lint baseline | **PASS**, 406 known / 0 new; full lint exit 1 видим, baseline не изменён |
| Offline Trivy full-module audit + existing policy classification | **FAIL**, ровно 3 HIGH; все 251 modules проверены coverage validation |
| Full scan collection / `--check-gate test` | **SKIP завершения / error 2**: Docker socket permission denied; затем отсутствует completed summary. Это не security PASS и не findings exit 10 |
| Actual local PostgreSQL migration/integration execution | **SKIP**, тот же недоступный Docker; binaries compile не назван SQL PASS |
| Online vulnerability DB refresh / Go proxy release downloads | **SKIP**, sandbox DNS/network; проверка official upstream pages выполнена через web tool |
| Remote обычный CI #15 | **SUCCESS по сообщению пользователя**, не новый security.yml run и не security acceptance |
| `git diff --check` | **PASS** |

Offline audit использует существующую Trivy DB с `UpdatedAt=2026-11-07T12:52:01.765289267Z`;
свежесть online базы не заявляется. SBOM пересоздан по текущему MVS, включая
effective replacements B7.3. Coverage checker подтвердил каждую module/version
pair; scanner запущен без ignorefile, без ignore-unfixed и severity exclusions.
`offline-module-summary.json` явно содержит `completed_full_scan:false`;
его нельзя подать вместо полного security evidence. Единственная попытка
полного collection остановилась на guard, повторов Docker не было.

После появления совместимого dependency fix на хосте/runner нужны обычные
проверки миграций и полный scan, например:

```bash
export GOMAXPROCS=2 GOFLAGS='-mod=readonly -p=2'
docker build --build-arg VERSION=b74 -t gocloudengine:b74 .
python3 scripts/ci/scan.py --image gocloudengine:b74 --output artifacts/b74/security --collect-only
python3 scripts/ci/scan.py --output artifacts/b74/security --check-gate test
```

Collection exit 0 не означает gate PASS. При текущем graph test gate должен
оставаться FAIL, даже если Docker и runtime gate исправны. Для принятия B7
нужны исчезновение трёх HIGH из полного graph, успешные полные security gates
и CI confirmation; **B7 BLOCKED** сохранён.

## CI repair — четыре сбоя run 42496292882

Изучены предоставленные `sql-pg16`, `sql-pg17`, `chromium-evidence` и
`container-evidence`. Выбранные исходные logs и локальные результаты сохранены
в ignored `artifacts/b7-run42496292882/`. Полный B7/security audit не повторялся.
Ниже отделены подтверждённые дефекты от гипотез, требующих реального rerun.

### PostgreSQL 17: отмена heartbeat при штатном завершении прохода

В `RunOnce` heartbeat выполняет SQL на pinned connection, владеющем session
advisory lock. Прежний teardown сначала отменял общий context и только затем
ждал goroutine. Если `leader.check` находился в SQL, штатное завершение прохода
прерывало запрос. Default pgx `DeadlineContextWatcherHandler` устанавливает
deadline соединения при отмене; прерванное чтение может закрыть session.
Следующий `pg_advisory_unlock` возвращает `driver: bad connection`, превращая
нормальное завершение в `ErrUploadLeadership`.

В удалённом PG17 failure последний успешный sample — `15:45:40.084734567Z`,
ошибка — `15:45:40.086300872Z`, при `Passes=5`, `Attempts=0`,
`LeadershipLosses=0`. Это соответствует ошибке unlock после последней успешной
выборки, а не обнаруженной heartbeat потере leadership во время обработки.
При ошибке без выполненных jobs существующий infrastructure backoff составляет
минуту; abandoned upload, созданный позже, не успевает обработаться за пять секунд
assertion. Увеличение test timeout не исправляет отмену здоровой session.

Исправление: отдельный stop channel прекращает дальнейшие heartbeat ticks;
текущий SQL завершается до отмены pass context и unlock. SQL timeout, parent
cancellation, обработка настоящих leadership failures и backoff сохранены.
Ошибка heartbeat/parent cancellation во время join возвращается из `RunOnce`,
даже если последний запрос статистики уже завершился. Unit regression удерживает
callback барьером и проверяет stop → завершение запроса → join без отмены context;
второй проверяет отмену родителем. Это проверка scheduler, не замена SQL теста.

Добавлен реальный PostgreSQL/pgx `TestUploadHeartbeatQueryContextLifetime`:
отдельная session удерживает advisory gate, `pg_stat_activity` доказывает, что
запрос pinned session заблокирован в сервере. Negative control отменяет запрос
и проверяет непригодность connection; positive control освобождает gate,
дожидается запроса, отменяет его уже завершённый context и проверяет unlock
и сохранение backend PID. Произвольный sleep для порядка транзакций не нужен.
Этот тест локально **скомпилирован, но не выполнен**. Дефект teardown подтверждён
кодом; соответствие исправления удалённому PG17 сбою требует rerun.

### PostgreSQL 16: persisted retry и возможная общая причина

`expected 6 / actual 1` относится к шести здоровым uploads, не к числу retry
ошибочного upload. После первой injected EOF его `reconcile_failures=1`,
`reconcile_next_at` отложен минимум на минуту, `cleanup_next_at` отсутствует.
`DueUploads` использует DB clock, `GREATEST(expires_at,reconcile_next_at)` и
keyset cursor; restart читает persisted state. В тесте ожидание expiry также
проверяется PostgreSQL, не сравнением Go/DB часов. Оснований менять backoff,
expected=6 или добавлять sleep не обнаружено.

Возможная общая причина с PG17: первоначальный `ErrorIs(EOF)` принимал joined
EOF + leadership teardown error. После discard закрытие физической session и
освобождение server advisory lock не обязаны завершаться синхронно; следующие
короткие `RunOnce` могли вернуть nil как skipped follower. Это объясняет один
выполненный cleanup, но исходный PG16 log не содержит нужных metrics/locks,
поэтому гипотеза **не подтверждена** и отдельный PG16 fix не заявляется.

Добавлена отдельная проверка отсутствия `ErrUploadLeadership` в injected EOF;
expected=6 и число проходов сохранены. При failure выводятся counters, `Skipped`,
pool stats и ограниченная SQL-агрегация pending/due/retries/rechecks. Lifecycle
test выводит policy, число coordinator holders и агрегаты journal до остановки
приложения. DSN, полная config, пароли и auth responses не выводятся. Для
окончательного вывода нужны PG16/17 повторы после исправления heartbeat.

### Chromium: синхронизация fixture и диагностика без изменения auth

Исходный log показывает успешный ответ первой вкладке и `signin_required`
во второй; он не содержит межвкладочной трассы и не доказывает причину.
В success fixture обнаружен artificial timeout **700 ms** для всех операций,
хотя test допускает ожидание HTTP entry до трёх секунд, а production budget —
**15 s**. Ответ первой вкладке отпускался сразу после запуска второй без
доказательства её ожидания на Web Lock.

Success fixtures теперь используют неизменённый production budget; отдельные
network/lock timeout tests явно сохраняют 700 ms и fail-closed assertions.
Two-tab test перед ответом требует один held и один pending native Web Lock;
оба результата, один HTTP refresh и совпадение состояния по-прежнему обязательны.
При failure сохраняется ограниченная трасса read/write: status, относительное
время, сравнения epoch/access, без значений токенов. `session.js`, reuse detection,
поведение при неизвестном refresh и durable intent marker не изменены.

Это устранение несогласованного fixture budget и диагностическое исправление,
**не доказательство**, что исходный `signin_required` вызван только timeout.
Если повтор покажет stale `refreshing` после передачи native lock, трасса поможет
отделить storage propagation от HTTP timeout. Локальный запуск остановлен до
теста: Chromium sandbox `setsockopt: Operation not permitted`, SIGTRAP.
Повторные неработающие запуски и обход sandbox не выполнялись.

### Docker Compose: воспроизведён отсутствующий service env_file

До исправления получен и сохранён stderr Compose **5.7.0**:
`env file /tmp/gce-compose-contract-repro-.../.env not found`.
`--env-file empty.env` управляет interpolation, но не заменяет обязательный
`env_file: .env` сервисов app/migrate. Игнорируемый `.env` отсутствует в чистом
runner checkout; пользовательский `.env` на developer host маскировал дефект
contract fixture. Это не дефект dev Compose и не доказанная Compose regression.

Тест создаёт fixture `.env`, использует isolated `--project-directory` и тестовые
credentials. При CLI failure сохраняются exit code и stderr, `CalledProcessError`
не подавляется, rendered config не логируется. Добавлен negative regression:
отсутствие fixture `.env` по-прежнему должно приводить к отказу. Dev ports 8080
и loopback DB, production isolation/secrets contracts и обязательность service
env_file сохранены. Реальные `.env`, data/ и volumes не использовались;
Docker daemon для `compose config` не требуется.

### Результаты и оставшаяся проверка

| Проверка | PASS / FAIL / SKIP |
|---|---|
| Remote 42496292882 Docker install/guard; Go unit/race/vet/lint | **PASS**, по артефактам/сообщению пользователя; remote lint 406 known / 0 new |
| Remote PG16 | **FAIL**, integration 100 PASS + 1 FAIL (172.202s), cmd/app 6 PASS (15.534s) |
| Remote PG17 | **FAIL**, integration 101 PASS (163.910s), cmd/app 5 PASS + 1 FAIL (24.423s) |
| Remote B4/B5 fixtures / Compose contracts | **FAIL**, соответственно 14/15 и 10/11; до текущих изменений |
| Remote production/restore, dev smoke, image equality/nonroot | **PASS**, сохранённый результат; здесь не повторялся |
| Heartbeat unit regression, 20 повторов | **PASS**, package execution 0.047s |
| Все unit tests `internal/maintenance` с `-race` | **PASS**, package execution 1.856s |
| Compose/backup Python contracts после исправления | **PASS**, 12 tests, 0.236s, настоящий Compose CLI, включая missing-env negative control |
| Integration binaries (`test/integration`, `cmd/app`) | **PASS compile only**, TestMain/SQL не выполнялись |
| `go vet -mod=readonly -p 2 -tags=integration ./internal/maintenance ./test/integration ./cmd/app` | **PASS** |
| Lint baseline после Go изменений | **PASS**, 406 known / 0 new; full lint exit 1 остаётся видимым, baseline не расширен |
| Python AST fixtures; `node --check` двух новых inline scripts; gofmt; `git diff --check` | **PASS**, browser execution этим не заменён |
| Реальные PG16/17 targeted regression / lifecycle после исправления | **SKIP локально**, Docker Unix socket permission denied; один preflight, без повторов и обхода |
| Two-tab Chromium после исправления | **SKIP локально**, запрещён запуск Chromium, тест не достигнут; это не functional FAIL/PASS |
| Новый удалённый run текущего patch | **SKIP**, commit/push/merge не выполнялись |

Вне sandbox запускать последовательно, из checkout этих изменений, с рабочим
Docker и свежим Chromium profile (fixtures создают его сами):

```bash
set -e
export GOMAXPROCS=2
export GOFLAGS='-mod=readonly -p=2'
unset GOCLOUD_RECOVERY_CHILD B6_SQL_BASELINE
python3 scripts/ci/docker_guard.py
for major in 16 17; do
  export GOCLOUD_TEST_POSTGRES_IMAGE="$(python3 -c 'import json,sys; print(json.load(open("scripts/ci/images.lock.json"))["postgres"+sys.argv[1]])' "$major")"
  go test -mod=readonly -p 2 -race -tags=integration -count=5 -timeout=5m \
    -run '^TestUpload(HeartbeatQueryContextLifetime|Reconciler(PendingErrorBackoffSurvivesRestart|LeadershipAndLimits|OldIOCanFinishAfterLeadershipLoss|CancelRateWaitRetriesUntouchedJobs))$' ./test/integration
  go test -mod=readonly -p 2 -race -tags=integration -count=3 -timeout=5m \
    -run '^TestProductionServeRolloutAndWorkerLifecycle$' ./cmd/app
done
.venv/bin/python test/acceptance/b4_browser.py B4Browser.test_two_tabs_refresh_once
.venv/bin/python test/acceptance/b5_browser.py
python3 -m unittest discover -s test/acceptance -p '*_test.py' -v
```

Это pending validation, не уже полученные PASS. Используются существующие
isolated testcontainers, тестовые credentials и временные каталоги; production
volumes не нужны. Нужен новый Actions run с полными PG16/17, fixtures и container
jobs; три HIGH остаются отдельными блокерами, готовность release не заявляется.
Одна целевая self-review выполнена: проверены defer/join/unlock ordering,
сохранение parent/SQL deadlines, bounded diagnostics и отсутствие секретов
в новых logs. На локальном lint инструмент не смог записать analysis cache
в read-only `$HOME/.cache/golangci-lint`; это warnings, full report и baseline
gate завершены (406/0), не scanner error или пропущенная проверка.
Следующие разделы — исторические срезы до run 42496292882; их remote/Docker SKIP
заменены только подтверждёнными результатами текущей таблицы.

## CI repair — первый GitHub Actions run 42490915229

### Причина и область исправления

По результатам первого удалённого run (предоставлены пользователем), Go job
прошёл, а Docker jobs получили `Docker Client 28.0.4 needs >=29.7.0 for archive
security fixes`. Label `ubuntu-24.04` фиксирует OS, но не версии её предустановленных
Docker Engine/CLI. Предыдущий CI вызывал guard без provisioning. Guard правильно
отказал; локальный Arch/Docker 29.9.3 не был доказательством CI compatibility.
При раннем отказе часть output directories отсутствовала, и upload-artifact
с `if-no-files-found: error` добавлял вторичную ошибку поверх исходной.

Добавлен общий **local composite action** `.github/actions/setup-docker`:
установка, затем **неизменённый** `scripts/ci/docker_guard.py`. Его используют
PostgreSQL matrix 16/17, browser, container в `ci.yml`, audit в `security.yml`
и candidate в `release.yml`. Reusable release verify вызывает исправленный CI.
Go job Docker не устанавливает. Каждый setup step ограничен **8 минутами**;
исходные job timeouts, read-only permissions, SHA-pinned external actions и
separate runtime/test vulnerability gates сохранены. `continue-on-error`,
security exceptions, `pull_request_target`, credentials/publication не добавлены.

### Официальные pinned packages

`setup_docker.py` читает `scripts/ci/docker.lock.json`. Пять устанавливаемых
Docker packages имеют **полные версии**, без latest, apt-cache latest selection,
convenience scripts или `curl | bash`:

| Package | Версия Ubuntu Noble amd64 |
|---|---|
| docker-ce | **5:29.9.3-1~ubuntu.24.04~noble** |
| docker-ce-cli | **5:29.9.3-1~ubuntu.24.04~noble** |
| containerd.io (включая bundled runc) | **2.4.2-3~ubuntu.24.04~noble** |
| docker-buildx-plugin | **0.38.1-1~ubuntu.24.04~noble** |
| docker-compose-plugin | **5.7.0-1~ubuntu.24.04~noble** |

Наличие releases проверено по [официальному Noble package index](https://download.docker.com/linux/ubuntu/dists/noble/pool/stable/amd64/).
Engine/CLI package version согласована с [Docker Ubuntu installation guide](https://docs.docker.com/engine/install/ubuntu/).
Ключ получается по HTTPS из `https://download.docker.com/linux/ubuntu/gpg`,
преобразуется локальным gpg; apt source использует **Signed-By** с этим keyring.
APT проверяет подпись Release/index и checksums packages. Непроверенные scripts
не исполняются, allow-unauthenticated/trusted=yes не используются. Новый key
fingerprint не выдумывался/не объявляется независимо pinned: trust bootstrap —
official Docker HTTPS key, как в vendor repository instructions.

APT refresh/install ограничены этим official source; Ubuntu/Microsoft сторонние
repo не используются для выбора Docker packages. Отсутствующий pinned version
приводит к ошибке, не к fallback на latest/старый Docker. Изначальные runner
prerequisites (curl, gpg, apt и т. п.) проверяются, а не устанавливаются плавающими
версиями. Package lock обновлять отдельно: сверить official index/подписанные
APT metadata, изменить полные pins, проверить actual versions и оба guard sides,
затем реальные PostgreSQL/browser/container/security/release jobs.

### Повторяемость и postconditions

Installer допускает **только GitHub-hosted Ubuntu 24.04 noble Linux/X64**, с
`RUNNER_ENVIRONMENT=github-hosted`. Local/self-hosted/Arch/ARM отвергаются до
privileged commands. Это CI provisioning, не пользовательская deployment команда.

Повторная установка использует exact pins + `--reinstall`/explicit held-package
handling: заменяет и вручную перезаписанные packaged plugin files. Удаляются
только установленные конфликтующие Docker/containerd/runc packages; нет purge,
volume removal, `down -v` или удаления `/var/lib/docker`. Старые известные Docker
APT source files заменяются единым Signed-By source, чтобы избежать keyring
conflict. Установленные package versions сверяются через dpkg, затем containerd
и docker **явно перезапускаются**: обновление одного CLI не принимается за fix
старого daemon. Pins удерживаются apt-mark hold в пределах disposable job.

Проверяются **Client и Server >=29.7.0**, и оба должны быть ровно **29.9.3**;
активные Compose/Buildx должны совпадать с lock. Отдельный unchanged guard после
installer ещё раз проверяет Client/Server. Все последующие команды направляются
на local Unix socket/default context. Изолированный Docker config приоритетно
использует packaged plugins; добавленный в PATH shim содержит **только Docker**,
так что setup-python/setup-go не затеняются системными Python/Go.
Пользовательские Docker credentials/daemon config/данные не перезаписываются и не удаляются.

### Artifacts и видимость исходной ошибки

Composite создаёт `artifacts/docker/setup.log` **до** запуска installer, затем
`guard.log`. `set -euo pipefail` сохраняет ошибку Python/apt/guard через `tee`.
В workflows upload выполняется с `always()` **и проверкой наличия files через
hashFiles**. Для пустого output нет отдельной upload error; исходный failed step
и failed job остаются. `if-no-files-found: error` сохранён для настоящего upload.
Security evidence включает `artifacts/` с setup diagnostics; release upload —
`dist/` плюс `artifacts/docker/`, чтобы ранний failure тоже сохранил причину.
Диагностические logs вне dist не объявляются checksummed release payload; upload
partial evidence не является release success и ничего не публикует.

### Локальные проверки 2026-11-08

| Проверка | Результат |
|---|---|
| Python regression suite (`GOMAXPROCS=2`) | **PASS**, 26 tests, 0.018s, в том числе 8 новых installer/wiring/error-visibility tests |
| Wrong host, floating/mismatched pins, repeated install, old client/daemon, package/plugin mismatch и apt failure | **PASS**, unit tests с mocked subprocess; реальная установка не подразумевается |
| YAML parse: 3 workflows + composite metadata, setup/artifact wiring | **PASS**, PyYAML доступен локально |
| Bash syntax composite steps / Python AST | **PASS**, без выполнения installation commands |
| `.tools/actionlint` для всех трёх workflows | **PASS** |
| `docker_guard.py` неизменён относительно fb13ba5 | **PASS** |
| `git diff --check` | **PASS** |
| Shellcheck | **SKIP**, инструмент отсутствует |
| Actual signed apt install + service restart на Ubuntu 24.04 runner | **SKIP локально**, Arch/sandbox, installer намеренно запрещает такой запуск |
| Новый GitHub Actions run после исправления | **SKIP — исправление не commit/push, remote rerun не выполнен** |
| Go/Docker/integration/race полный повтор | Не запускался: код приложения/Go modules не менялся, задача ограничена CI provisioning |

Evidence — ignored `artifacts/b7-ci-docker/` (Python/actionlint results и полный
patch/stat). После разрешённого пользователем commit/push проверить на настоящем
runner: signed apt setup, dpkg pins, Client/Server 29.9.3, plugins, success guard,
затем все PG16/17/browser/container jobs. Security/release должны использовать тот
же setup; известные три module HIGH продолжают блокировать test audit независимо
от успешной установки Docker. Недоступность pinned packages, будущие изменения
runner package/service layout или public repo network — реальные failure modes;
они не превращаются в PASS и не обходят guard. Обновление конфигурации подготовлено,
**B7 не объявляется завершённым**.

## B7.3 — оставшиеся Go findings (2026-11-07)

Продолжен существующий B7.2 audit, без повторного общего review или PDF changes.
`main` / `f91a709`, прежние незакоммиченные B7 changes сохранены. Новых SQL migrations,
backend/auth/upload/session changes, broad dependency update, commit/push нет.

### Минимальные исправления и стабильность tidy

Проверены три официальных релиза, скачанные пользователем штатным Go на хосте:
`/tmp/gce-b73-download.json`, cache `/tmp/gce-b73-modcache`. Все download entries
без errors. Независимо пересчитаны Go **h1** для ZIP, go.mod и распакованного source
каждого модуля; все совпадают с download JSON и cached `sum.golang.org` lookup.
`GOSUMDB=sum.golang.org`, checksum verification не отключалась. Полный ZIP/source
проверен, а не только .ziphash filename. Evidence — `artifacts/b73/integrity.json`.

| Module | До → resolved source | Go minimum | Проверенный ZIP h1 |
|---|---|---|---|
| `github.com/go-jose/go-jose/v4` | 4.1.4 → **4.1.6** | 1.24.0 | `h1:sNRkftxFJxwsILiQukqp5z83QBSmntVwmgRY7AqBDO4=` |
| `golang.org/x/net` | 0.60.0 → **0.62.0** | 1.26.0 | `h1:18ELalfM5+XNRwzM2nYqXsZQ9ByS1uhj2O/U7+5jqRY=` |
| `google.golang.org/grpc` | 1.82.0 → **1.83.2** | 1.25.0 | `h1:EManeRomTObA0BU7I8vXgg/78uE5MJ9M8B39EX2WscU=` |

Все minimum совместимы с текущим Go 1.27.3. Сначала проверены обычные `require`
pins в temporary modfile: **tidy удаляет все три**, поскольку packages не входят
в app/наши tests. Такой нестабильный update не применён. В `go.mod` добавлены
**только три version-specific `replace` на официальные releases того же module
path**. Они сохраняются после `go mod tidy -diff`. Это стандартная
[замена содержимого module](https://go.dev/ref/mod#go-mod-file-replace), не local
fork/stub, fake version или исключение уязвимости. Wildcard replacements не введены:
новая upstream selected version не принуждается назад к сегодняшнему fix.

`go.sum` не изменился относительно начала B7.3: эти graph-only sources не
импортируются checkout packages; tidy не требует новых sum entries. Новые sources
отдельно проверены по h1/Go checksum DB; штатная Go checksum verification остаётся
включена при download/первом использовании. При появлении реальных imports Go
может потребовать normal go.sum update — readonly CI не пропустит его молча.
Снять override можно, когда upstream requirements выбирают patched version;
после этого повторить inventory/security/tidy. Ни unused imports ради pinning,
ни изменение migration driver/runner не понадобились.

### Inventory без сокрытия старых requirements

`go list -m -json all` сохраняет исходный selected Version и отдельный Replace.
Scanner теперь использует **Replace.Version фактического source** для same-path
published release. `dependency-scope.json` отдельно сохраняет selected/resolved
pairs (`module_replacements`); raw Go JSON также сохранён. Local, cross-path и
failed replacements дают tool error, а не ложный patched/PASS.
Runtime/test package scope остаётся по исходному import/module path.

Canonical SBOM содержит все **251 versioned modules**. Effective version diff
с B7.2 — **ровно три** изменения из таблицы; modules не удалены и не скрыты.
Покрытие scanner требует каждую effective pair. HIGH, graph-only и unfixed по-прежнему
блокируют; security exceptions не добавлены. Это не простая перемаркировка SBOM:
Go resolver реально направлен на проверенные source archives новых версий.

Свежие `go list -deps` inventories: runtime **18 modules** (с main), tests с
integration tags **58**; их версии и package sets **полностью совпали с B7.2**.
Все пять affected module paths отсутствуют в обоих import inventories.
Дополнительно собраны свежий `cmd/app` binary и integration test binary (compile
only, **TestMain не запускался**): `go version -m` показывает **17 / 56 dependency
modules**, соответственно; ни один из пяти affected modules не linked.
Build использовал локальный `go1.27.3-X:nodwarf5`, не является release attestation.
Migrate 4.20.1/pgx5, migration lock/context/ownership code и schema 12 не изменены.

### Статус каждого исходного HIGH

Path/affected-symbol подробности из B7.2 ниже сохранены и не исследовались заново.
«Graph-only» здесь описывает app/наши test builds, а не любой host tool/process.

| Advisory | B7.3 | Достижимость / блокировка |
|---|---|---|
| CVE-2026-116587 / GHSA-mgcc-cww5-fp2q | **Исправлен**, go-jose 4.1.6 | Ранее graph-only; actual imports/binaries по-прежнему отсутствуют. RSA bounds regression PASS. |
| CVE-2026-78661 / GO-2026-6860 | **Исправлен**, x/net 0.62.0 | Ранее graph-only; HTML text coalescing regression PASS. |
| CVE-2026-84304 / GHSA-vp52-pcj8-j9qc | **Исправлен**, grpc 1.83.2 | Ранее graph-only; source fix включает DATA fragmentation fix >=1.83.1. |
| CVE-2026-84445 / GHSA-2v4p-qf9q-27wj | **Исправлен**, grpc 1.83.2 | Ранее graph-only; patched xDS missing-authority handling. |
| GHSA-hrxh-6v49-42gf | **Исправлен**, grpc 1.83.2 | Ранее graph-only; включает RBAC/transport fixes >=1.82.1. |
| CVE-2026-41567 / GHSA-x86f-5xw2-fm2r | **BLOCKER**, docker/docker 28.5.2+incompatible | Graph-only в Go builds. Daemon exploit surface оценивается отдельно; host guard PASS 29.9.3 по сообщению пользователя. Это не устраняет module finding/CI host риск. |
| CVE-2026-42306 / GHSA-rg2x-37c3-w2rh | **BLOCKER**, тот же Docker module | Graph-only в Go builds; malicious container/docker cp mount race относится к внешнему daemon. Нет исключения. |
| CVE-2026-32286 / GHSA-jqcq-xjh3-6g23 | **BLOCKER**, pgproto3/v2 2.3.3 | Graph-only; decoder отсутствует в binary, но malicious PostgreSQL риск возникнет в использующем v2 tool/client. Нет v2 fixed release. |

Для оставшихся Docker findings нет patched legacy module path; для pgproto3/v2
нет известного fixed release. Текущие проверенные migrate 4.20.1 и dktest 0.4.6
по-прежнему держат эти requirements: у migrate есть **явные** legacy Docker и
optional pgx/v4/v2 dependencies, у dktest — legacy SDK. Root droprequire/обновление
одного testcontainers не удаляют этот upstream graph. Все текущие root requirements
проходят tidy; удаление произвольной строки вернётся при tidy либо не уберёт
транзитивный requirement. Переписывать migration protocol, подменять v2 на v3
несовместимым module path или вырезать dependency graph fork-ом не стали.
Следующий безопасный путь — upstream migration/dependency-hygiene release; до
него три findings видимы и блокируют полный audit. Graph-only автоматически
безопасным не объявлен, никаких advisory waiver не добавлено.

### Выполненные проверки и ограничения

| Проверка | Результат B7.3 |
|---|---|
| ZIP/go.mod/source h1 + cached Go sumdb для 3 fixes | **PASS** |
| `go mod tidy -diff` (offline, root checkout) | **PASS**, replacements не исчезают, go.sum прежний |
| `go mod verify` в исходном regular cache | **PASS**, `all modules verified`; плюс независимые h1 checks новых 3 sources |
| Scanner regression suite | **PASS**, **18 tests**, 0.006s, в том числе actual version, scope и rejection неподдержанных replacements |
| go-jose upstream `TestRsaKeyChecks` | **PASS**, top-level + 13 subtests, package execution **0.038s** |
| x/net upstream `TestTextNodeCoalescing` | **PASS**, top-level + body/foster subtests, **0.009s** |
| App build + integration test **compile only** | **PASS**, actual binary inventory 17 / 56 deps, affected paths отсутствуют |
| Fresh imports + full canonical offline module SBOM scan | Inventory **PASS**; module audit **FAIL: 3 HIGH**, было 8, **5 устранены** |
| Host PDF Chromium E2E | **PASS**, user-confirmed 1 test / **6.261s**, Chromium **156.0.8078.79**; здесь не повторялся |
| Host Docker guard | **PASS**, user-confirmed Client/Server **29.9.3**; sandbox Docker не вызывался |
| Lint baseline | Сохранён user-confirmed **PASS**, 406 known / 0 new; Go sources/config/baseline B7.3 не менял; full lint не повторялся |
| SQL/migration execution и race, полный image/reachability scan | **SKIP в sandbox**, недоступный Docker/network; binary compile не назван SQL PASS |
| Remote GitHub Actions | **SKIP — remote GitHub Actions execution not verified** |
| `git diff --check` | **PASS** |

Для экономии места temporary writable cache использует symlinks к прежним
read-only modules. Первая `go mod verify` там завершилась **exit 1**: Go verifier
отклоняет symlink module roots как `is not a directory`. Это не checksum mismatch.
Результат не засчитан PASS: verify повторён в исходном regular cache и прошёл;
новые три regular source dirs/ZIP/go.mod дополнительно полностью сверены по h1.
`mod-verify.log` с исходным exit 1 сохранён. Checksum DB, checks и findings не
отключались. Тяжёлые jobs параллельно не запускались.

Evidence — ignored `artifacts/b73/`: `integrity.json`, raw download/source graph,
`dependency-scope.json`, `modules.cdx.json`, `modules-vulnerabilities.json`,
`security-summary.json` (**completed_full_scan:false**), binary metadata,
upstream tests JSONL, python-tests.log, tidy/mod-verify logs. Сканер использовал
cached Trivy DB UpdatedAt **2026-11-07T12:52:01Z**, без обновления DB/исключений.
PDF bytes, manifest и tests B7.3 не изменял. Upstream grpc test suite не запускался;
его packages не входят в app/tests. Для gRPC fix подтверждены official source,
checksum, advisory versions и offline scan, без заявления о выполнении gRPC tests.

### Точные хостовые проверки (последовательно)

Ниже — оставшаяся проверка, а не уже выполненный PASS. Использовать local Docker
context и изолированные existing integration fixtures, без пользовательских volumes.

```bash
export GOMAXPROCS=2
export GOFLAGS='-mod=readonly -p=2'
go mod verify
go mod tidy -diff
python3 scripts/ci/docker_guard.py
export GOCLOUD_TEST_POSTGRES_IMAGE="$(python3 -c 'import json; print(json.load(open("scripts/ci/images.lock.json"))["postgres17"])')"
env -u GOCLOUD_RECOVERY_CHILD -u B6_SQL_BASELINE go test -mod=readonly -p 2 -tags=integration -race -count=1 -timeout=5m -run '^(TestMigrationHelpersPreserveCallerDB|TestMigrationLockDeadlineCannotAcquireLater|TestMigrationSQLFailureDirtyAndResources|TestMigrationSQLCanOutlastAdvisoryLockBudget|TestB6IndexMigrationPreservesExistingRows)$' ./test/integration

docker build -t gocloudengine:b73 .
python3 scripts/ci/scan.py --image gocloudengine:b73 --output artifacts/b73/online-security --collect-only
# Два отдельных вызова/steps; test gate ожидаемо FAIL по 3 advisory:
python3 scripts/ci/scan.py --output artifacts/b73/online-security --check-gate runtime
python3 scripts/ci/scan.py --output artifacts/b73/online-security --check-gate test
```

Запустить оба gate независимо даже при exit 10 первого (`set -e` не должен
пропустить второй). Не использовать temporary symlink cache для host mod verify.
Полный B7 здесь не повторялся. Финальная приёмка остаётся **B7 BLOCKED**, пока
не разрешены три module blockers и незавершённые acceptance checks.

Файлы B7.3: **go.mod**, **scripts/ci/scan.py**, **scripts/ci/scan_test.py**,
**docs/B7_IMPLEMENTATION.md**. **go.sum не изменён в B7.3**; прежние B7/B7.1
изменения этого файла сохранены. Одна целевая self-review; миграции/production
архитектура не менялись, commit/push не выполнялись.

## PDF.js remediation — 3.11.174 → 6.5.438 (2026-11-07)

Этот раздел — актуальный результат для PDF; BLOCKED_UNPATCHED и SKIP получения
архива в исторических B7.2/B7.1 ниже больше не описывают текущие assets.
Выполнена только работа с PDF.js, его integration/lifecycle, тестами и документами.
Go modules, SQL, upload/session protocols, CI versions и lint baseline не менялись.
Commit/push не выполнялись, тяжёлые B7 suites не повторялись.

### Получение и integrity

На хосте Node **26.13.0**, npm **12.2.2**. Registry fetch из sandbox дал EAI_AGAIN,
поэтому использованы официальные npm metadata из host npm cache и предоставленный
пользователем архив `/tmp/pdfjs-dist-6.5.438.tgz`, скачанный на хосте через npm.
URL из metadata: `https://registry.npmjs.org/pdfjs-dist/-/pdfjs-dist-6.5.438.tgz`.
Независимо вычислен SHA-512 всего архива, **точное совпадение** с npm `dist.integrity`:

```text
sha512-vg8Pw1x+AFKy4AMDvhuWl5cOYV8d698UoEANoFFhc79hqXDnZQqnOXoxw3HG907WHOg1JYOvLhP756boddFxpA==
```

Metadata указывают upstream signatures/attestation, но их криптографическая
проверка отдельно не выполнялась; SHA-512 не объявляется такой проверкой.
Не запускались install/lifecycle scripts, не устанавливались npm dependencies.

Из verified archive перенесены **194 файла**, каждый побайтово сопоставлен с
соответствующим tar member, SHA-256 записаны в `assets/vendor.lock.json`:

- official `legacy/build/pdf.min.mjs` и matching `pdf.worker.min.mjs`;
- LICENSE (с прежним именем `PDFJS-LICENSE.txt`), полные `cmaps/`, `standard_fonts/`
  вместе с upstream licenses;
- `wasm/jbig2_nowasm_fallback.js`, `openjpeg_nowasm_fallback.js` и их licenses.

Выбран **legacy compatibility build той же patched 6.5.438**, с официальными
polyfills. Generic build при локальной проверке font parsing потребовал
отсутствующий `Math.sumPrecise`; legacy build устраняет этот compatibility gap
без собственных изменений vendor bytes. Это не возврат к уязвимой версии.
Node-only optional canvas package, WASM binaries, QuickJS/sandbox, viewer,
renderer worker и source maps не добавлены. Старые UMD `.js` files удалены.

[Upstream release 6.5.438](https://github.com/mozilla/pdf.js/releases/tag/v6.5.438)
подтверждён. [CVE-2024-4367 / GHSA-wgrm-67xf-hhpq](https://github.com/mozilla/pdf.js/security/advisories/GHSA-wgrm-67xf-hhpq)
исправлен upstream начиная с 4.2.67; обновление bytes, а не CSP/отключение eval,
является remediation. Проверки registry provenance/новой online vulnerability DB
не заявляются на основании доступного offline scan.

### Интеграция и безопасность

`getPDFJS()` асинхронно импортирует same-origin ES module; worker URL указывает
на matching `.mjs`. Classic UMD script удалён из index template. Ошибка загрузки
module остаётся в обычном preview error UI; отмена проверяется после import до
чтения blob/запуска parser. Login/session bootstrap не зависит от PDF module.

Найденное несовместимое API исправлено: в PDF.js 6 у `PDFDocumentProxy` больше нет
`destroy()`. Теперь preview владеет **loading task весь срок документа**, включая
после resolve; close/cancel/error уничтожают task/worker. Поздний результат после
abort не возвращает закрытый документ в UI, повторный cleanup идемпотентен.
HiDPI render использует `canvas` + явный `transform`, а не внешний context transform,
который новый renderer может заменить. Page navigation/zoom/download сохранены.

CSP middleware не менялся: `script-src 'self'` без unsafe-eval/wasm-unsafe-eval,
worker-src/font-src/connect-src прежние. `useWasm:false` использует JS decoder
fallbacks того же release; заданы локальные CMap/font/fallback URLs.
`isEvalSupported:false` оставлен как defense in depth, без исключения advisory.
WASM/qcms ICC conversion не включён: встроенный fallback может давать меньшую
точность цвета. PDF scripting/sandbox не подключается; runtime не скачивает CDN
libraries и не требует Node. Полное чтение preview blob в память остаётся прежним
ограничением A18, которое этот пакет не меняет.

Security policy теперь содержит installed_version 6.5.438 и
PATCHED_VERSION_VENDORED; `exceptions: []` сохранён. Любой новый HIGH по-прежнему
блокирует соответствующий gate. Старые regression cases для уязвимой 3.11.174
сохранены: они проверяют, что прежний HIGH никогда не принимается автоматически.

### Только целевые проверки

| Проверка | Результат |
|---|---|
| npm archive SHA-512, 194 byte-for-byte matches + lock SHA-256 | **PASS** |
| `scripts/ci/assets.py` + актуальный browser CycloneDX | **PASS** |
| Offline Trivy browser SBOM | **PASS**, pdfjs-dist **6.5.438** действительно inventoried; PDF HIGH/CRITICAL **0**, CVE-2024-4367 отсутствует; browser blocking findings **0** |
| `GOMAXPROCS=2 GOCACHE=/tmp/gce-b72-go-cache go test -mod=readonly -p 2 ./internal/web` | **PASS**, package execution 0.008s; включая ES-module MIME и 404 для удалённых UMD assets |
| Targeted Node parser/UI lifecycle suite | **PASS**, **7 tests**, ~0.16s; реальные API/worker читают 2 страницы, text/font data и drawing operators, отклоняют invalid PDF; отдельные UI tests проверяют task ownership, close/abort/error, HiDPI, navigation/zoom |
| Security/scanner/lint/guard Python regression suite | **PASS**, 15 tests, 0.005s; baseline не изменён |
| JS syntax / E2E Python syntax | **PASS** |
| Chromium PDF rendering E2E | **PASS на хосте**, подтверждён пользователем: 1 test, **6.261s**, Chromium **156.0.8078.79**. Локальный sandbox запуск по-прежнему SKIP (socket/startup запрещены). |
| Registry signatures/SLSA attestations | **SKIP**, отдельно не проверялись, integrity не приравнивается к provenance |
| Новая online DB / full image + runtime/reachability gates | **SKIP**, сеть/Docker недоступны; browser-only PASS не является full runtime PASS |
| Full Go/race/PG/B7 suites | Не повторялись: только PDF assets/JS и узкие regression tests, без backend/module changes |
| `git diff --check` | **PASS** |

Offline Trivy использовал прежнюю DB UpdatedAt **2026-11-07T12:52:01Z**,
`--skip-db-update --skip-java-db-update --offline-scan --ignorefile=`. Inventory
coverage и конкретная version проверены отдельно; отсутствие результатов scanner
не принималось за PASS. Evidence в ignored `artifacts/b7-pdf/`: npm metadata,
archive-verified.json, browser.cdx.json/browser-vulnerabilities.json,
security-summary.json, node-tests-final.log, go-web-tests.log,
security-policy-tests.log, trivy.log.

Node command (без установки packages; требуется использованный Node 26):

```bash
GOMAXPROCS=2 UV_THREADPOOL_SIZE=2 node --test --test-isolation=none --test-concurrency=1 test/acceptance/pdf_test.mjs
```

Явный `--test-isolation=none` дал **7 assertion-level results**. Локальный запуск с
default child isolation отчитался только за file-level result и не использован
как доказательство выполнения семи tests. Node не имеет canvas: предупреждения
об optional `@napi-rs/canvas`/Path2D ожидаемы; inert DOMMatrix в parser test **не**
является renderer/polyfill проверкой и не доказывает browser compatibility.

В existing real-backend E2E выделен отдельный
`RealBackend.test_pdf_preview_module_lifecycle_and_download`: настоящий Go +
изолированный PostgreSQL, upload двухстраничного PDF со шрифтом/цветными страницами,
реальный canvas pixel check, zoom, next/prev, byte-identical download, close/reopen
и strict CSP. Нет route mocks; spy только наблюдает parser options. **Здесь не
запускался**. На разрешённом хосте с pinned Playwright из README:

```bash
export GOMAXPROCS=2
export GOFLAGS='-mod=readonly -p=2'
python3 scripts/ci/docker_guard.py
CHROMIUM_PATH=/usr/bin/chromium .venv/bin/python test/acceptance/b7_e2e.py RealBackend.test_pdf_preview_module_lifecycle_and_download
```

Этот отдельный запуск не включает 1001-folder, refresh/TOTP и другие B7 scenarios.
Полный существующий browser CI продолжит находить PDF test через unittest discovery.
Одна целевая self-review выполнена; итог PDF security remediation **PASS**.
Позднее пользователь подтвердил Chromium acceptance **PASS** на хосте (см. B7.3);
общий B7 по-прежнему **BLOCKED**.

Изменённые файлы этого шага: `assets/vendor.lock.json`, `internal/web/static/js/app.js`,
`internal/web/templates/index.html`, `internal/web/handler_test.go`,
`internal/web/static/vendor/pdfjs/` (удалённые UMD, новые modules/resources),
`internal/web/static/vendor/README.md`, `scripts/ci/vulnerability-policy.json`,
`test/acceptance/b7_e2e.py`, новый `test/acceptance/pdf_test.mjs` и
`test/acceptance/fixtures/preview.pdf`, `README.md`, `docs/B7_IMPLEMENTATION.md`.

## B7.2 — точечный triage и строгий security gate (2026-11-07)

Исторический срез B7.2: из восьми Go findings пять исправлены B7.3 выше.
Заявления о blocked получении PDF archive/старых assets заменены PDF remediation.

Этот раздел заменяет прежние решения об исключении PDF.js ниже. B7/B7.1 целиком
не повторялись. `main` / `f91a709`, незакоммиченные изменения B7/B7.1 сохранены.
Go modules и vendored JS **не изменены в B7.2**: неподтверждённые версии, checksums,
перемаркировка старых bytes и исключения ради зелёного gate не применялись.

### Восемь HIGH: dependency paths, affected code и достижимость

Повторно собраны только Go inventories с `GOMAXPROCS=2`, `GOFLAGS='-mod=readonly
-p=2'`, writable `GOCACHE=/tmp/gce-b72-go-cache`. `go list -deps -json ./cmd/app`,
`go list -deps -test -tags=integration -json ./...` и `go list -m -json all`
завершились успешно за 1.03s. Выбранные **251 versioned modules** совпадают с
B7.1. Для всех восьми findings соответствующие модули отсутствуют в обеих import
inventories. Это доказательство отсутствия их Go packages в выбранных сборках,
а не универсальная оценка безопасности CI или подтверждённый govulncheck result.
Другие build tags, внешние инструменты и отдельно установленный daemon сюда не входят.

В таблице `root` — GoCloudEngine, `M` — `github.com/golang-migrate/migrate/v4@4.20.1`,
`E` — `github.com/containerd/errdefs/pkg@0.3.0`. Стрелки обозначают requirements
выбранного module graph, включая `// indirect`, а не вызовы функций. `Нет/нет` —
нет в production Go binary / собственных test binaries, включая integration tags.

| Advisory | Dependency path; installed / affected | Affected package/API | Production/tests; фактическая достижимость и риск | Исправление |
|---|---|---|---|---|
| [CVE-2026-41567 / GHSA-x86f-5xw2-fm2r](https://github.com/moby/moby/security/advisories/GHSA-x86f-5xw2-fm2r) | root → M → `github.com/docker/docker@28.5.2+incompatible`; legacy <=28.5.2 | `github.com/docker/docker/daemon`, archive extraction через `PUT /containers/{id}/archive` | Нет/нет. GoCloudEngine не встраивает daemon. Но CI обращается к внешнему Docker: malicious image + compressed archive upload на уязвимом daemon позволяют исполнение с его правами. Версия SDK не доказывает версию daemon. | Legacy path: fixed release нет. Moby/v2 daemon >=2.0.0-beta.14; Engine >=29.5.1. Guard проекта строже: Client **и** Server >=29.7.0. |
| [CVE-2026-42306 / GHSA-rg2x-37c3-w2rh](https://github.com/moby/moby/security/advisories/GHSA-rg2x-37c3-w2rh) | root → M → `docker/docker@28.5.2+incompatible`; legacy <=28.5.2 | daemon: `docker cp` volume bind-mount setup | Нет/нет. Отдельный daemon может быть атакован работающим malicious container при копировании/подмене mount target; возможны host overwrite/DoS. Изоляция и patched daemon обязательны даже без linked legacy packages. | Те же fixed paths/versions; legacy исправления нет. Module finding остаётся blocking. |
| [CVE-2026-116587 / GHSA-mgcc-cww5-fp2q](https://github.com/go-jose/go-jose/security/advisories/GHSA-mgcc-cww5-fp2q) | root → M → `github.com/go-jose/go-jose/v4@4.1.4`; affected <=4.1.5 | `go-jose/v4`, parsing RSA private JWK (`rawJSONWebKey.rsaPrivateKey`, `rsa.PrivateKey.Validate`) | Нет/нет. В текущих сборках нет этого JWK parser. Если optional driver/tool начнёт принимать attacker-controlled JWK, избыточные RSA параметры вызывают CPU DoS (особенно Go >=1.24). | **4.1.6** опубликована. Targeted update возможен как кандидат, но загрузка/совместимость здесь не проверены. |
| [CVE-2026-32286 / GHSA-jqcq-xjh3-6g23](https://pkg.go.dev/vuln/GO-2026-4518) | root → M → `github.com/jackc/pgproto3/v2@2.3.3`; all v2 versions | `pgproto3/v2.DataRow.Decode`, `Frontend.Receive` | Нет/нет. Основной pgx/v5 использует другой package path. У v2 client crafted negative DataRow length от malicious/compromised PostgreSQL приводит к panic. Это также риск для optional/upstream test clients, если их запускать. | В v2 **нет известного исправления**. Нужен upstream отказ от pgx/v4/v2 requirements либо проверенный upstream fix, а не замена module path без API проверки. |
| [CVE-2026-78661 / GO-2026-6860](https://pkg.go.dev/vuln/GO-2026-6860) | root → M → `golang.org/x/net@0.60.0`; affected <0.62.0 | `golang.org/x/net/html`, `Parse*` / `ParseFragment*` | Нет/нет. Текущие сборки не вызывают этот parser; при появлении import parsing многих коротких text runs вызывает квадратичные allocations/CPU. Обработка недоверенного HTML в tools/tests тоже потенциально затронута. | **0.62.0**. Нет проверенного package payload в кеше; targeted upgrade не применён. |
| [CVE-2026-84304 / GHSA-vp52-pcj8-j9qc](https://github.com/grpc/grpc-go/security/advisories/GHSA-vp52-pcj8-j9qc) | root → E → `google.golang.org/grpc@1.82.0`; affected <=1.83.0 | grpc `internal/transport`, receive buffer accounting HTTP/2 DATA | Нет/нет. Приложение/тесты не запускают этот gRPC server. При использовании в новом tool/service миллионы маленьких frames вызывают heap exhaustion даже в пределах flow-control windows. | **1.83.1**; общий кандидат для всех трёх grpc findings — **1.83.2**. |
| [CVE-2026-84445 / GHSA-2v4p-qf9q-27wj](https://github.com/grpc/grpc-go/security/advisories/GHSA-2v4p-qf9q-27wj) | root → E → `grpc@1.82.0`; publisher affected <=1.83.1 с исправленными ветками ниже | `grpc/xds.NewGRPCServer`, routing interceptor + HTTP/2 transport | Нет/нет. Требуется xDS server и успешно установленный transport; отсутствие `:authority` и `Host` вызывает panic. В текущих сборках xDS нет; для внешних tools/server это отдельный DoS риск. | **1.82.2 / 1.83.2 / 1.84.0**. Кандидат 1.83.2 также покрывает DATA fragmentation. |
| [GHSA-hrxh-6v49-42gf](https://github.com/grpc/grpc-go/security/advisories/GHSA-hrxh-6v49-42gf) | root → E → `grpc@1.82.0`; affected <1.82.1 | `internal/xds/rbac`, `internal/transport` | Нет/нет. xDS policy translation может fail-open/panic; stream-reset flood — CPU DoS. Нет импортов этих packages в выбранных сборках, но потенциальный RBAC bypass не списан только из-за graph-only label. | **1.82.1**; кандидат 1.83.2 покрывает все три известных grpc findings. |

Все восемь остаются blocking в test/module-graph audit. Отсутствие imports
сужает текущую exploit surface, но не удаляет уязвимый requirement и не отменяет
риски host tools, upstream tests, будущих imports или compromised CI images.
Никаких Docker/graph-only исключений не активировано. Pre-restart Docker 29.9.3
не является свежей проверкой host после reboot.

### migrate/dktest: можно ли удалить legacy Docker минимальным update

Проверены [migrate latest 4.20.1](https://github.com/golang-migrate/migrate/releases/tag/v4.20.1),
его [go.mod на фиксированном tag](https://raw.githubusercontent.com/golang-migrate/migrate/v4.20.1/go.mod),
[dktest releases](https://github.com/dhui/dktest/releases) и cached go.mod/ZIP 0.4.6.
Последний видимый dktest tag 0.4.6 (отмечен upstream как pre-release) всё ещё
требует legacy Docker. Migrate уже использует Moby split API/client, но **одновременно**
явно требует `docker/docker@28.5.2+incompatible` и `dktest@0.4.6`. Даже удаление
старого Docker из dktest без изменения migrate не уберёт явный requirement M.

`go mod why -m github.com/docker/docker` даёт путь:
`internal/database → migrate/database/pgx/v5 → pgx/v5.test → dktest →
docker/api/types/container`. Это **upstream driver tests**, а не наши compiled
test binaries: `go test ./...` не запускает тесты зависимостей. Отдельно у migrate
есть requirements optional drivers (включая pgx/v4), поэтому переход нашего pgx
не устраняет весь upstream graph.

Проверенного релиза, убирающего оба legacy requirements, не найдено. Root
`-droprequire` не удаляет транзитивный requirement. `replace` на Moby/v2 имеет
иной module/package API; fork с вырезанным go.mod, downgrade migrate или новый
migration runner без lifecycle/SQL validation — необоснованные изменения.
Они не применялись. Следующий узкий шаг — upstream dktest migration на split
SDK плюс migrate dependency hygiene/release; затем review MVS diff и existing
migration/integration suite. Testcontainers update сам по себе этот путь не меняет.

Для трёх модулей с доступными fixes кандидат **за пределами этого sandbox**:

```bash
# В отдельном checkout: сеть + writable Go cache, штатная checksum verification.
GOMAXPROCS=2 go get github.com/go-jose/go-jose/v4@v4.1.6 golang.org/x/net@v0.62.0 google.golang.org/grpc@v1.83.2
git diff -- go.mod go.sum
```

Не использовать `go get -u`, `GOSUMDB=off`, fake stubs/versions или автоматическое
принятие неизвестных MVS changes. Это **не выполненное обновление**: cached ZIP
для этих модулей отсутствуют, package fetch недоступен, итоговые Go requirements
и regression results кандидата не проверены. Два legacy Docker и pgproto3/v2
finding такой update всё равно не устраняет.

### PDF.js: реальное исправление заблокировано, acceptance удалена

Vendored **3.11.174** всё ещё affected
[CVE-2024-4367 / GHSA-wgrm-67xf-hhpq](https://github.com/mozilla/pdf.js/security/advisories/GHSA-wgrm-67xf-hhpq):
upstream affected <=4.1.392, first patched **4.2.67**. Affected renderer достижим
через `app.js → getPDFJS().getDocument()` при preview загруженного PDF. Это browser
runtime asset, хотя его нет в Go package imports. Успех эксплуатации известного
пути зависит от eval; `isEvalSupported:false` и CSP — defense in depth, **не**
обновление зависимости. Открытие недоверенного PDF в origin с browser session
нельзя признать безопасным на основании graph/import анализа Go.

Upstream подтверждает maintained release
[6.3.289](https://github.com/mozilla/pdf.js/releases/tag/v6.3.289). Это не drop-in
UMD replacement: нужно перейти с `.js`/`window.pdfjsLib` на ES modules `.mjs`,
согласовать worker той же версии, проверить дополнительные font/CMap/WASM
resources, MIME, CSP и asset lock/лицензии. Preview и E2E нельзя переключать на
несуществующие/непроверенные files. Версии, digests и bytes не выдумывались.

Одна попытка package metadata fetch для `proxy.golang.org/.../@latest` и одна
для `registry.npmjs.org/pdfjs-dist/latest` дали `URLError: [Errno -3] Temporary
failure in name resolution`. Fixed package archives в доступном кеше не найдены.
Web browse позволил проверить advisory/release descriptions, но не получить
проверяемую distribution в workspace. Повторных сетевых/Docker попыток и обхода
sandbox не предпринималось. Upgrade, новая совместимость PDF preview и browser
security regression — **SKIP, требуются проверенные upstream package bytes**.

Реальное изменение B7.2: из `scan.py` удалены acceptance/expiry/hash bypass и
PASS_WITH_ACCEPTED_RISK. `vulnerability-policy.json`: `exceptions: []`, PDF status
BLOCKED_UNPATCHED. Каждый HIGH/CRITICAL блокирует свой gate, даже со старым
`risk_accepted:true` в импортированном finding. Старые summaries отвергаются
source fingerprints; verdict всегда пересчитывается по проверенным raw reports.

### Проверки, lint и resource budget

| Проверка | B7.2 |
|---|---|
| Свежие production/test imports + MVS | **PASS**, 1.03s, 251 dependencies, прежний graph; 8 affected modules не linked |
| Offline reports + новая blocking policy | **FAIL**, 8 Go HIGH + отдельный PDF HIGH; reuse B7.1 Trivy DB UpdatedAt `2026-11-07T12:52:01Z`, без заявления о свежем online scan |
| Security/lint/Docker guard unit regressions | **PASS**, 15 tests, 0.005s; включены отдельные runtime/test verdicts, graph-only blocking, PDF HIGH без acceptance и запрет stale acceptance |
| Vendored asset hashes + browser SBOM | **PASS**, старые bytes/версии; это не исправление PDF и не browser compatibility test обновления |
| GitHub workflow actionlint | **PASS**, все три workflow |
| Lint baseline по сохранённому full report | **PASS**, 406 прежних, **0 новых**; baseline/config не расширены, Go sources B7.2 не менял |
| Полный scanner/image/reachability gates | **SKIP**, Docker permission denied уже установлен B7.1; отсутствует completed evidence, известные HIGH при этом остаются FAIL |
| PostgreSQL integration / race повтор | **SKIP**, Docker недоступен; dependencies/Go code B7.2 не менял; прежние неполные PG runs не названы PASS |
| Go unit/race повтор | **SKIP**, успешные B7.1 219/219 сохранены; Go code/modules не изменены, затронутые Python regressions выполнены |
| PDF upgrade + проверка нового viewer | **SKIP**, fixed distribution недоступна, старый viewer не подменён частично |
| Remote GitHub Actions | **SKIP**, remote execution not verified |
| `git diff --check` | **PASS** |

Полный raw lint exit 1 означает существующие 406 findings; baseline gate не скрывает
новые: regression tests проверяют новый fingerprint, изменённый текст и лишнюю
копию прежнего warning. Debt сокращается отдельными малыми исправлениями с удалением
только исчезнувших fingerprints; ratchet не расширяется при текущей работе.

Initial `go list -test` потребовал запись в read-only `~/.cache/go-build` (exit 1).
Повтор с writable `/tmp/gce-b72-go-cache` завершился PASS. Это ограничение cache,
не SQL/security finding. Тяжёлые jobs параллельно не запускались, Docker не вызывался.
Одна целевая self-review проверила изменённые policy/scanner/tests/docs; production
code, migrations, upload/session/durability protocols не изменены.

Evidence (ignored `artifacts/b72/`): `dependency-scope.json`, `advisory-paths.json`,
`module-why.txt`, `offline-security.json` (явно `completed_full_scan:false`),
`browser.cdx.json`, `lint-evidence.json`, `python-tests.log`, `actionlint.log`.
Raw findings — сохранённые `artifacts/b71/resume/modules-mvs-vulnerabilities.json`
и `browser-vulnerabilities.json`; SHA-256 использованных reports записаны в
`offline-security.json`. Это не completed scan evidence для online gate.

### Точные проверки вне sandbox (последовательно, только isolated fixtures)

Следующие команды **не запускались здесь**, требуют разрешённых Docker/network,
официального Go toolchain и выполняются после проверки/установки новых dependencies.
Проверить, что Docker context локальный и тесты не используют пользовательские mounts.

```bash
export GOMAXPROCS=2
export GOFLAGS='-mod=readonly -p=2'
python3 scripts/ci/docker_guard.py
python3 scripts/ci/test.py integration --postgres 16
python3 scripts/ci/test.py integration --postgres 17
python3 scripts/ci/test.py critical --postgres 17

docker build -t gocloudengine:b72 .
python3 scripts/ci/scan.py --image gocloudengine:b72 --output artifacts/b72/online-security --collect-only
# Выполнить оба gate независимо, даже если runtime вернул exit 10:
python3 scripts/ci/scan.py --output artifacts/b72/online-security --check-gate runtime
python3 scripts/ci/scan.py --output artifacts/b72/online-security --check-gate test

# После реального обновления PDF/worker/resources и vendor.lock:
python3 scripts/ci/assets.py --sbom artifacts/b72/updated-browser.cdx.json
GOMAXPROCS=2 go test -mod=readonly -p 2 ./internal/web
# Установка pinned browser harness описана в README; временный profile/PG/storage.
CHROMIUM_PATH=/usr/bin/chromium .venv/bin/python test/acceptance/b7_e2e.py
```

При запуске через automation оба gate должны иметь отдельные steps (как в workflow),
чтобы `set -e` внешней оболочки не пропустил второй. Не выполнять `compose down -v`
над пользовательским project. Для PDF сначала получить upstream package + npm
integrity/provenance, сверить archive, vendor API/worker и **все реально требуемые**
resources одной версии, изменить loader/E2E/lock, затем запускать эти проверки.
Известный первый patched tag сам по себе не рекомендация вернуться к устаревшему
релизу 4.2.67. B7 остаётся BLOCKED до настоящего устранения/проверенного разрешения
findings и недостающих acceptance результатов; новых исключений нет.

B7.2 изменил только: `.github/workflows/security.yml` (название runtime gate), `README.md`, `docs/B7_IMPLEMENTATION.md`,
`internal/web/static/vendor/README.md`, `scripts/ci/scan.py`,
`scripts/ci/scan_test.py`, `scripts/ci/vulnerability-policy.json`.

## B7.1 — узкая remediation и восстановление после перерыва

Ниже — сохранённый срез B7.1. Его PDF acceptance отменена B7.2 выше.
Разделы «Исторический срез B7» дальше
сохраняют прежние измерения и не подменяют незавершённые проверки после updates.
Коммит/push не создавались, схема 12 и runtime/upload/session code не менялись.

### Минимальные updates

- `github.com/klauspost/compress`: **1.18.6 -> 1.20.2**. 1.18.7 исправляет
  CVE-2026-63209, но 1.20.2 также закрывает обнаруженный при проверке
  CVE-2026-116591 / GHSA-fpmh-frq8-7rj8 (zstd panic, affected <=1.20.1).
  Выбрана минимальная версия, исправляющая оба известных advisory.
- `github.com/moby/go-archive`: **0.2.0 -> 0.3.0**, CVE-2026-17106.
- `github.com/moby/sys/user`: **0.4.0 -> 0.4.1**, требуется go-archive 0.3.0.
- Testcontainers/core и postgres module остаются **0.44.0**. Проверенная 0.45.0
  обновляла бы также Moby API/client, docker/go-connections, properties,
  go-ansiterm и другие requirements. Она не устраняет legacy Docker requirement
  golang-migrate. У совместимого меньшего патча — только 3 version changes.
  go-archive стал direct requirement из-за нового integration regression test.

Новый `TestB71ArchiveExtractionStaysInsideRoot` выполняет настоящую extraction
двухступенчатой symlink chain в t.TempDir. Он проверяет safe entry и отсутствие
файла за extraction root, независимо от возвращённой ошибки. До перерыва:
patched 0.3.0 + race PASS; временный modfile с 0.2.0 — ожидаемый FAIL (создан
`victim/newfile`). PASS этого test сохранился также в PG16/17 JSONL. Это проверка
dependency extraction, не изменение application storage/A02.

### Четыре исходных HIGH: advisory, ranges и paths

| CVE / GHSA | До B7.1; affected / fixed | Path и результат |
|---|---|---|
| [CVE-2026-63209 / GHSA-259r-337f-4rfw](https://github.com/klauspost/compress/security/advisories/GHSA-259r-337f-4rfw) | compress 1.18.6; <=1.18.6 / 1.18.7 | integration/cmd tests -> testcontainers/postgres 0.44 -> testcontainers 0.44 -> go-archive/compression -> compress/zstd. Affected function s2.NewDict не импортировалась, но модуль обновлён; finding устранён. |
| [CVE-2026-17106 / GHSA-hfg8-hc9c-6c3h](https://github.com/moby/go-archive/security/advisories/GHSA-hfg8-hc9c-6c3h) | go-archive 0.2.0; Reviewed DB <0.3.0 / 0.3.0 | tests -> testcontainers -> go-archive. Tar extraction может писать за destination. Исправлено 0.3.0, подтверждено regression/negative control. Publisher page указывает affected <0.2.2, reviewed API <0.3.0; оба относят 0.2.0 к affected, проверенный fix — 0.3.0. |
| [CVE-2026-41567 / GHSA-x86f-5xw2-fm2r](https://github.com/moby/moby/security/advisories/GHSA-x86f-5xw2-fm2r) | legacy docker/docker <=28.5.2; fixed legacy version **нет**. Moby/v2 <2.0.0-beta.14 / beta.14; Engine <29.5.1 / 29.5.1 | root -> golang-migrate 4.20.1 -> legacy docker/docker 28.5.2 requirement. `go mod why`: pgx/v5 driver upstream tests -> dktest -> docker/api/types/container. Docker daemon package не импортируется runtime или нашими integration tests. Finding **остаётся**, не списан автоматически. |
| [CVE-2026-42306 / GHSA-rg2x-37c3-w2rh](https://github.com/moby/moby/security/advisories/GHSA-rg2x-37c3-w2rh) | те же legacy/Moby/Engine ranges и fixes | тот же graph-only path. Daemon docker cp mount race при volume mounts и symlink substitution. Finding **остаётся**; обновление testcontainers не обновляет host daemon и не снимает legacy requirement migrate. |

Saved source evidence: `artifacts/b71/upstream-advisories.json`, module-graph
before/after и `security/dependency-scope.json`. Последний содержит настоящие
pre-restart Go import inventories и Docker Client/Server **29.9.3**. При возобновлении
`go list -m -json all` повторён без tests: выбранный MVS graph совпал с сохранённым.
Это не новая attestation текущего daemon: теперь socket закрыт sandbox.

### Влияние на CI/Docker и предложения исключений

Docker findings нельзя считать безвредными только потому, что они test-only.
Daemon exploit может скомпрометировать runner/host; compress/archive при обработке
недоверенных данных могут падать или писать вне destination. Testcontainers имеет
доступ к Docker API, поэтому CI с недоверенным PR-кодом должен оставаться на
одноразовом runner без production secrets/volumes и общего постоянного daemon.

Добавлен `docker_guard.py`: **оба Client/Server >=29.7.0**, unknown/prerelease
builds отклоняются. 29.5.1 исправляет два daemon advisory, а 29.7.0 учитывает также
archive escape fix для Docker Engine/CLI. Guard выполняется перед Docker jobs и
integration runner. Проверка version не заменяет доверие к image, патчам vendor и
изоляцию runner. Pre-restart 29.9.3 PASS, после перерыва — недоступен Server.

Для **каждого** CVE-2026-41567/GHSA-x86f-5xw2-fm2r и
CVE-2026-42306/GHSA-rg2x-37c3-w2rh можно предложить отдельное исключение только
для `github.com/docker/docker@v28.5.2+incompatible` в **module-graph-only** scope,
не дольше **2026-11-21**. Условия: свежий import graph без daemon/legacy packages
в runtime и tests, свежий preflight обоих Docker >=29.7.0, trusted digest-pinned
images, disposable runner без пользовательских mounts/secrets, отсутствие
compressed archive upload в недоверенные containers. Любое изменение imports,
SDK/daemon/image policy, severity или новый advisory требует немедленного review;
по сроку — update migrate/SDK либо новое обоснованное решение. **Предложения не
активированы**, audit продолжает блокировать. Текущий sandbox не позволяет даже
подтвердить свежий daemon preflight; принимать исключения сейчас нельзя.

### Gate separation и полнота inventory

Runtime gate включает runtime modules/image/browser и runtime reachable findings.
Отдельный test audit включает compiled tests и upstream/module-graph dependencies;
HIGH/CRITICAL там по умолчанию тоже блокируют. Workflow сначала собирает evidence,
затем независимо выполняет оба именованных gate, даже если первый FAIL. Collection
exit 0 не называется security PASS. Raw reports сохраняются без ignore-unfixed.

Обнаружен и исправлен пробел каталога: Syft go.mod-only в offline-среде вернул 65
components, опустив legacy Docker (раньше было 71). Такой нулевой HIGH результат
**не засчитан**. Canonical module SBOM теперь строится из выбранного MVS graph:
**251 versioned dependencies**, с runtime/compiled-tests/graph-only labels;
Go/Syft output сохранён отдельно. Coverage check требует присутствия каждой
выбранной пары module/version в scanner result. Regression test запрещает
исчезновение graph-only Docker из inventory. Это не новые установленные modules
и не массовое обновление dependencies.

Offline Trivy по полной inventory дополнительно выявил graph-only HIGH:
CVE-2026-116587 (`go-jose/v4` 4.1.4), CVE-2026-32286 (`pgproto3/v2` 2.3.3),
CVE-2026-78661 (`x/net` 0.60.0), CVE-2026-84304, CVE-2026-84445 и
GHSA-hrxh-6v49-42gf (`grpc` 1.82.0). Они не импортируются runtime/нашими tests,
но **не исключены** и требуют отдельного triage. Их исправления не включены
в узкие 3 updates B7.1. Поэтому module audit сейчас **FAIL: 8 HIGH** — два Docker
и шесть дополнительных, а не ложный PASS неполного каталога.

PDF.js — отдельный **неисправленный HIGH CVE-2024-4367/GHSA-wgrm-67xf-hhpq**,
affected <=4.1.392, fixed 4.2.67, vendored остаётся 3.11.174. `isEvalSupported:false`
и CSP — меры ограничения риска, не доказательство устранения уязвимости.
Существующая hash/version/severity/date-bound policy теперь явно обозначает
**temporary risk acceptance**, не patched/not-affected; при её применении verdict
может называться только PASS_WITH_ACCEPTED_RISK. Review deadline не продлён:
2027-02-07. Raw HIGH остаётся. B7.1 runtime gate сейчас SKIP, не такой PASS.
Новых PDF/Docker исключений или frontend/UMD->ESM migration не сделано.

### Сохранённые результаты, interruption и exit statuses

| Проверка | Фактический результат B7.1 |
|---|---|
| Go unit/race после updates | **PASS**, сохранённые summary exit 0, 219 результатов в каждой группе, 8.40s / 9.85s. Повторно не запускались. |
| archive regression/race | **PASS** до перерыва и сохранённые PASS events в обоих PG JSONL; vulnerable negative control — ожидаемый exit 1. |
| lint baseline | **PASS**, saved full_lint_exit=1, known=406, new=0. Baseline/config не расширены. |
| guard/scanner/lint Python tests | PASS до перерыва (12); после recovery добавлен inventory regression, лёгкий suite PASS (14). |
| PG16 / PG17 full integration + race | **INCOMPLETE / SKIP завершения**: saved cmd/app PASS (6 в каждом), integration top-level PASS 97 / 82, но итогового integration package PASS и runner summary нет. Частичные результаты не означают PASS всего suite. |
| Повторный PostgreSQL / Docker preflight | **SKIP**: permission denied `/var/run/docker.sock`. Исключение sandbox не запрашивается и не обходится; approval policy never. |
| Offline MVS/module + browser scan | **Выполнен**, cached Trivy DB UpdatedAt 2026-11-07T12:52:01Z, обновление DB не заявляется. Module audit **FAIL: 8 HIGH**; исходные compress/archive HIGH отсутствуют; PDF HIGH сохранён. |
| Полный runtime image + runtime/test govulncheck gates | **SKIP**, полный resumed scan завершился error 2 на Docker preflight; прежний govulncheck JSONL пуст. Нет completed evidence — нет PASS. |
| Remote GitHub Actions | **SKIP — remote GitHub Actions execution not verified**, commit/push запрещены. Runner должен удовлетворять Docker guard. |
| actionlint / Python syntax / git diff --check | PASS после recovery; без повторного полного B7-аудита. |

Причины кодов разобраны отдельно:

- **1** у полного golangci-lint — реальные legacy findings, а не ошибка tool.
  Baseline wrapper возвращает 0 только при exact existing fingerprints/counts.
  В negative control с archive 0.2.0 Go test exit 1 ожидаем: фиксируется breakout.
  Нельзя приписывать exit 1 незавершённым PG runs: финальный code не сохранился.
- **127** в pre-restart shell — отсутствующий `/usr/bin/time`/попытка выполнить
  внешний `time` после env assignment и случайная команда
  `.tail_not_a_command=none`. Это ошибки диагностической shell-обвязки, не ошибки
  Go приложения. Они не засчитаны PASS и не требуют повторения успешных suites.
- **2** у первого scanner wrapper — `go list ... ./cmd/app -json` ошибочно считал
  `-json` import path (Go exit 1). Исправлено: `-json` находится до patterns; это проверяет отдельный regression test.
  Нынешний error 2 — другая причина: Docker client exit 1 из-за sandbox permission
  denied, корректно преобразованный в SCANNER_ERROR. Пустые/partial/stale reports
  не превращаются в успешный gate.
- Syft offline сообщил ошибку только optional latest-version probe; процесс
  inventory exit 0, но полнота каталога была недостаточна. Поэтому результат
  заменён canonical MVS inventory/coverage checks, а не объявлен чистым scan.

### Lint debt и дальнейшее сокращение

406 warnings не исправлялись массово. Сохранён exact path/linter/message/source
multiset baseline. Новое нарушение, повтор сверх baseline count или замена старого
на другое — FAIL; это подтверждено новыми лёгкими regression tests. Сокращать долг
следует малыми тематическими изменениями с targeted tests, полным lint report и
удалением **только исправленных** fingerprints из baseline. Расширение baseline
для новых нарушений не допускается; raw exit 1/report остаются видимыми.

Evidence recovery: `artifacts/b71/resume/recovered-results.json`,
`partial-security-summary.json`, `modules-mvs.cdx.json`, raw module/browser reports,
`full-scan-attempt.log` и Python test log. Partial summary явно **не** является
completed full-scan evidence и не принимается `scan.py --check-gate`.

### Изменённые файлы именно B7.1

`.github/workflows/ci.yml`, `.github/workflows/release.yml`,
`.github/workflows/security.yml`, `go.mod`, `go.sum`, `docs/B7_IMPLEMENTATION.md`,
`scripts/ci/docker_guard.py`, `scripts/ci/docker_guard_test.py`,
`scripts/ci/lint_test.py`, `scripts/ci/scan.py`, `scripts/ci/scan_test.py`,
`scripts/ci/test.py`, `scripts/ci/vulnerability-policy.json`,
`test/integration/b71_dependency_security_test.go`.

## Исторический срез B7 до remediation B7.1

## Подтверждённые пробелы и сохранённое покрытие

До B7 CI выполнял только vet/race/build без integration tags, lint, форматирования,
mod tidy/verify, browser tests, container/restore smoke, SBOM или release pipeline.
Docker builder имел плавающий Go minor, Actions и base images — плавающие tags.
Tailwind CLI не был закреплён; vendor README не содержал checksums/provenance.
Web handler хранил неиспользуемую auth service; Storage.Open не определял lifetime
reader после отмены metadata context. DESIGN по-прежнему предлагал удалять blob
после transaction error, destructive fsck/age cleanup, называл UI non-goal и S3
простым adapter. Эти утверждения исправлены, A02_DESIGN помечен историческим проектом.

B1–B6 уже добавили основное SQL/HTTP/security покрытие. Оно сохранено, а не
реализовано повторно:

| Инвариант | Уже существующие реальные regression tests |
|---|---|
| move внутрь/из удаляемого дерева, owner lock, share visibility | `TestMoveAndDeleteFolderAreSerialized` (четыре порядка операций) |
| конкурирующие uploads и reservations, atomic conversion | `TestB3ParallelPayloadsCannotShareQuota`, `TestB3ConcurrentReservationsAndAtomicConversion` |
| cancellation/expiry/live writer, zero-byte/count quotas | `TestB3ReservationCancellationAndUnknownCommits`, `TestB3ExpiredReservationDoesNotReleaseLiveWriter`, `TestB3ZeroByteCountAndConcurrentFoldersShares` |
| реальный COMMIT с потерей ACK, rollback, crash/restart | `TestUploadCompletionWireCommitEOF`, `TestB3ReservationSurvivesWireCommitEOF`, `TestUploadReconcilerWireCommitEOF`, HTTP/reconciler crash suites |
| rotation/reuse, TOTP replay, factor change revocation, cleanup retention | `TestB4ConcurrentRotationAndReuse`, `TestB4TOTPConcurrentLoginAndRollback`, `TestB4ConcurrentEnrollmentAndSessionRevocation`, `TestB4RevokeFamilyWaitsForConcurrentRotation`, остальные B4 tests |
| pagination 1001/5001+, owner/scope, live pages | B5 PostgreSQL pagination suite и B5 Chromium fixtures |
| реальные FK, deep folders, errors/backlog, DB outage | `TestB6JanitorDeepChainAndBoundedPass`, `TestB6JanitorSkipsFailuresAndHonorsOwnerLock`, `TestB6DatabaseOutageForbidsDestructiveMaintenance` |
| pending T2, committed blobs, uncertain publication | `TestB6FsckPreservesPendingDuringT2AndCommittedAfterCommit`, B6 filesystem faults и A02 reconciliation suite |
| truncated/oversize/cancel/slow HTTP uploads и cleanup reservations | production admission, upload cancellation/deadline/receiver suites |
| GET/HEAD/Range/416, short response/final fragment, slow clients | `internal/httpx` real HTTP/1, HTTP/2/deadline tests |
| owner isolation, shares after delete/move, capability log redaction | integration IDOR/move/share tests; httpx logging tests |
| invalid URL/TTL/upload bounds, startup/shutdown/migration/readiness | B1/B2/B5 config/lifecycle/migration/readiness suites |

SQL ordering использует реальные транзакции, channels и PostgreSQL lock barriers;
`-race` не заменяет SQL invariants. Ожидание реального expiry/idle timeout в отдельных
старых тестах остаётся проверкой времени, не доказательством порядка транзакций.

## CI jobs и проверка фактического исполнения

`ci.yml` запускается для PR, push в main и как reusable workflow. Ubuntu 24.04,
минимальные `contents: read`, checkout без persisted credentials, explicit bash с
`-e -o pipefail`, timeout каждого job, cancellation устаревших runs. Нет
`pull_request_target`, write credentials, registry login или `continue-on-error`.

- `go` (20 min): unit, race, vet, gofmt, `go mod verify`, проверка tidy через отдельный
  временный modfile, pin consistency, полный lint с explicit baseline gate, пять
  ограниченных fuzz targets и actionlint. setup-go кеширует Go dependencies/builds.
- `postgres` (matrix 16/17, 20 min): полный `-race -tags=integration` suite **и**
  `./cmd/app`, integration vet. PG17 дополнительно повторяет 12 критических SQL
  tests трижды. Major images immutable, реальные Docker Testcontainers; production
  DSN/volumes не используются. Оба majors оправданы существующим параметризованным
  harness: 16 соответствует Compose, 17 — исходному integration harness.
- `browser` (15 min): hash-locked Python deps, Playwright Chromium; B5 suite с
  унаследованными B4 fixture tests и отдельный B7 real backend E2E.
- `container` (20 min): проверка vendor/Tailwind, host `make build VERSION=ci`,
  Docker build, сравнение binary bytes, nonroot runtime + image SBOM, production
  TLS/readiness/grants/XFF/paired restore, dev Compose и B2 Python contracts.

`scripts/ci/test.py` сохраняет JSONL/summary с командой, временем и exit code,
проверяет обязательные имена и PASS counts. Пропущенные integration tags,
отсутствующий Docker/major/test или skip обязательного test не дадут зелёный job.
Наследованный `GOCLOUD_RECOVERY_CHILD` удаляется из окружения integration runner.
Каждый `go test` имеет timeout 10m, внешний runner — 15m. Crash helpers исполняются
дочерними процессами через существующие crash tests, не подменяют suite.

Artifacts содержат test JSON, summary, полные lint reports, browser logs,
container/smoke reports; retention 14 дней (security/release — 30). На нормальном
завершении и ошибках fixtures удаляют только созданные ими containers/projects и
временные volumes. B7 E2E дополнительно обрабатывает SIGTERM. При жёстком убийстве
runner cleanup best effort; jobs рассчитаны на ephemeral GitHub-hosted runner.

## Добавленные узкие tests

- `TestB7JanitorDuringUploadFinalization`: реальная PostgreSQL T2 удерживается после
  INSERT до COMMIT. Janitor пропускает занятого owner, не удаляет новый blob, затем
  удаляет старый trash после release. Строгий 15s context, channels, без sleep ordering.
- `TestDownloadHandlerOwnsReaderThroughHEADAndRange`: reader жив до окончания GET,
  HEAD, Range/416 и закрывается ровно один раз; HEAD не читает body. Metadata context
  уже отменён, но поток остаётся доступен.
- `TestOpenReaderOutlivesAcquisitionContext`: Local Open/Seek/Read после отмены
  acquisition context; новый Open с отменённым context отклоняется.
- `TestCLIProcessExitCodes`: настоящий subprocess/main/os.Exit для no args, unknown
  command, version, help, bad flags и запрещённого destructive fsck. Cwd/env отдельные,
  `.env` и настоящая БД не читаются.
- Fuzz: folder cursor scope/roundtrip, name normalization/path rejection, bounded PHC
  parsing без запуска Argon2, bounded JSON, upload budget arithmetic. Upload filenames
  покрывает name fuzz; multipart truncation/boundaries уже покрыты receiver/HTTP tests.
  Budget 3s/target, 2 workers, timeout 30s; seeds также входят в обычный go test.
- Пять Python tests проверяют scanner policy, отсутствие данных/ошибки tool,
  exact mitigation/CRITICAL handling и запрет использования stale lint JSON/empty scanner inventory.
- Два реальных response-body leaks в старых HTTP tests закрыты без изменения
  deadline/framing поведения приложения.

## Настоящий Chromium E2E

B4/B5 — настоящие страницы Chromium/Web Locks, но controlled HTTP fixture; это
**не** E2E с Go/PostgreSQL. Их 15 tests сохраняются без дублирования.

`test/acceptance/b7_e2e.py` запускает настоящий Go binary, CLI migrations/user create,
PostgreSQL 17 с PGDATA tmpfs, loopback random ports, временный storage/cwd и fresh
browser context. Между сценариями backend перезапускается для изоляции limiter;
production rate limits/reuse detection/TOTP validation не отключаются.

Три сценария: login/error UI, 1001 папка с UI pagination, PNG/PDF upload/preview,
download bytes/SHA-256 и настоящий API 404; genuine JWT expiry с 30s server leeway,
два запроса из двух вкладок за Web Locks barrier и ровно один server refresh,
logout propagation/reuse; TOTP enrollment, отзыв прежних access/refresh, login и
повтор кода (401). Refresh tokens не выводятся в новые diagnostics/assert messages.
PDF renderer проверяется с фактическими getDocument options и CSP.

TCP readiness PG проверяется через `pg_isready -h 127.0.0.1`, чтобы временный
Unix-socket init server не считался готовым. Wait predicates — function expressions,
совместимые со strict CSP; CSP bypass не включается. API responses не подменяются.
Ожидание wall-clock JWT/TOTP относится к реальному сроку действия, не SQL ordering.

Playwright 1.64.1 (Chromium revision 1248 / 156.0.8078.4), greenlet 3.5.6,
pyee 14.0.0, typing_extensions 4.16.0 закреплены PyPI hashes для Linux amd64 Python
3.12/3.14. Локально использован system Chromium **156.0.8078.79**; bundled Chromium
на настоящем GitHub runner ещё не проверен. Firefox/Safari не тестировались.

## Контракты A20 и совместимость

Storage.Open context ограничивает **acquisition**. После success caller владеет
независимым io.ReadSeekCloser до Close; отмена metadata context не закрывает reader.
Handlers закрывают его после ServeDownload, включая HEAD/416/errors. Отмена context
не прерывает уже заблокированный local filesystem syscall. Transfer deadlines
покрывают network writes и final buffered output отдельно от metadata deadline.

Сохранён существующий local-compatible интерфейс; S3/ranged reopen/spooling,
bounded network I/O/Close, publication/durability и maintenance capabilities требуют
отдельного проекта. Новых speculative interfaces нет. Package docs также фиксируют
владение DB pools/transactions, unknown COMMIT и bounded read-only maintenance.
Неиспользуемая auth dependency web handler удалена; API authorization не изменена.

A02/B3 reservations, B4 sessions/TOTP, B5 pagination и B6 fsync/cleanup не переписаны.
Production/dev Compose меняются только pinning images в рамках A20. `go.mod` tidy
лишь переводит testcontainers-go 0.44.0 из indirect в direct: существующий restore
integration test импортирует его `/exec`. **Версии Go modules и go.sum не изменены.**

## Verified toolchain, images, Actions и assets

Go **1.27.3** одинаков в go.mod, setup-go и Docker builder. Локальный Go имел
`-X:nodwarf5`; финальные unit/race/vet/PG17/release дополнительно выполнены официальным
Go 1.27.3, загруженным с go.dev и проверенным SHA-256
`65efbc80fdc1fa2cd2631cad5b481777a68e8725f34e89f50fc6ac714e379b40`.

Sources: [Go downloads](https://go.dev/dl/), registry manifest HEAD digest (Docker Hub /
GCR), official GitHub release APIs/tag refs и action.yml по точному SHA.
Actions используют Node 24; Node 20 больше не является поддерживаемым выбором для
нового workflow ([GitHub notice](https://github.blog/changelog/2026-09-23-node-20-is-no-longer-available-in-github-actions/)).
Требуется hosted runner с Node 24 support (>=2.327.1); remote execution не подтверждён.

Exact image pins:

| Назначение | Image |
|---|---|
| builder | `golang:1.27.3-alpine@sha256:fa3d596898d9f126af7c01d14ee7597bab3f39cccf392ef36b69fe77cd681f18` |
| postgres16 | `postgres:16-alpine@sha256:aa6cb33cf4c19c765cefcf48d96176258800870a9a1e930ad126200f9d825139` |
| postgres17 | `postgres:17-alpine@sha256:3540c0362c809df084ffac0ae69fe794515f9de92692f02178bcdce0ef0302ac` |
| runtime | `gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab` |
| proxy | `haproxy:3.2-alpine@sha256:96ec3c75a9264ba94e733eeacb44051ed6e7b79bb77a73c2c36f236b6423f1f0` |

Actions (official tag -> verified commit):

| Action | Version | SHA |
|---|---|---|
| checkout | v7.0.1 | `3d3c42e5aac5ba805825da76410c181273ba90b1` |
| setup-go | v7.0.0 | `b7ad1dad31e06c5925ef5d2fc7ad053ef454303e` |
| setup-python | v7.1.0 | `6d4fd22b20465ccc0f7354476588e8df7c9ca0e0` |
| upload-artifact | v7.0.2 | `cf430e030ddbb5b0abf93d22962f4752f3646cd9` |

Tools: golangci-lint v2.15.0, actionlint v1.7.12, syft v1.57.0, trivy v0.76.2, tailwindcss v3.4.17, govulncheck v1.9.0.

Tool archives проверяются SHA-256 из lock, executable извлекается без распаковки
произвольных archive paths; remote installer scripts не исполняются. govulncheck
собирается из exact module version с проверенным Go module sum и включённым sumdb.
Dockerfile не требует плавающего Dockerfile frontend image. UID/GID runtime 65532,
секреты в build не передаются. Зависимости не скачиваются в runtime.

`assets/vendor.lock.json` фиксирует component versions/licenses/SHA-256; Lucide и
PDF.js дополнительно проверены по **официальным npm tarball SHA-512 integrity** и
bytes, Inter — upstream v4.1 file. Единственный Lucide transform — удаление final
sourceMappingURL. Tailwind standalone 3.4.17 закреплён URL/hash, CSS побайтно совпал
с temporary rebuild. Backend build CSS не генерирует. `.dockerignore` теперь
сохраняет embedded vendor README: иначе local/container binary имели разные inputs.
Обычный build не требует Node. Процедура обновления — vendor README и README.

## Release candidate и воспроизводимость

`release.yml`: tag `v*` или явный dispatch, checkout фиксированного event SHA с
проверкой dereferenced commit, reusable CI как prerequisite. Без write permissions,
GitHub secrets, registry login и автоматической публикации. На candidate job:

1. Чистое дерево, exact official Go, version validation, fixed revision/source epoch.
2. Linux/amd64, CGO=0, GOAMD64=v1, GOEXPERIMENT empty, GOENV/GOWORK off,
   `-mod=readonly -trimpath -buildvcs=false -ldflags='-s -w -buildid= ...'`.
3. Два binary builds должны совпасть; tar/gzip с фиксированными metadata;
   build-info.json, Go binary/browser SBOM, SHA256SUMS.
4. Nonroot image, OCI version/revision labels; извлечённый `/app` должен побайтно
   совпасть с host release binary. API/TLS/readiness/grants/restore smoke итогового image.
5. Полный security scan. Любая scanner error/finding блокирует последующие steps.
6. Только при успехе — local image export, final recursive checksums + sha256sum verify,
   upload candidate artifacts. Публикация остаётся отдельным будущим решением.

Локально выполнен `--allow-dirty` dry-run (metadata dirty=true, не настоящий release),
повторный build в другом output directory дал идентичные binary **и tar.gz**.
Image binary совпал с кандидатом и `make build` официальным Go. Итоговый app
содержит templates/static/migrations, проверенные через E2E/SQL/smoke и byte equality.
Побайтная воспроизводимость доказана для binary/archive при одинаковых inputs,
platform/toolchain/Python/zlib. OCI layers и SBOM timestamp/UUID не объявляются
побайтно воспроизводимыми; runtime image ID и SBOM сохраняются отдельно.

## SBOM, scanner findings и release blockers

Syft генерирует CycloneDX для Go binary (20 components в проверенном build), всех
Go modules (71) и final container; отдельный browser CycloneDX содержит 4 components
с file hashes/provenance. Trivy проверяет modules/image/browser, govulncheck —
reachable Go symbols. Сырые reports никогда не фильтруются `ignore-unfixed` или
blanket ignore files. Сохраняются Trivy DB metadata/SHA-256 и govulncheck DB dates.
Для точного повторения scan нужен тот же public DB snapshot/cache; БД уязвимостей
намеренно обновляется и не архивируется целиком. Tool failure/offline/malformed/no
report = **exit 2**, blocking findings = **exit 10**. Это отдельные FAIL, не отсутствие
уязвимостей. `security.yml` weekly/manual отделяет внешние DB outages от PR тестов;
release gate остаётся fail-closed.

| Finding | Реальный результат |
|---|---|
| `CVE-2026-41567`, `CVE-2026-42306`, Docker module 28.5.2 | HIGH, **release blocked** |
| `CVE-2026-63209`, klauspost/compress 1.18.6 (scanner fix 1.18.7) | HIGH, **release blocked** |
| `CVE-2026-17106`, moby/go-archive 0.2.0 (scanner fix 0.3.0) | HIGH, **release blocked** |
| PDF.js 3.11.174, `CVE-2024-4367` | HIGH в raw report; existing mitigation проверена E2E; это не patched library |
| `GO-2026-5932`, x/crypto OpenPGP | module-only, reachable findings 0; OpenPGP не импортируется |
| Debian DLA-4845-1 / DLA-4792-1 / DLA-4854-1 / DLA-4867-1 | UNKNOWN, ca-certificates/tzdata; сохранены для triage |

Четыре blocking HIGH относятся к testcontainers import graph, не присутствуют в
runtime Go dependencies/image SBOM. Это не доказательство их безвредности для
тестовой инфраструктуры и не основание автоматически пропустить строгий module
gate. Например [Docker advisory](https://github.com/moby/moby/security/advisories/GHSA-rg2x-37c3-w2rh)
относится к daemon; finding legacy monolithic Go module требует отдельного анализа,
а не слепого перехода на новый SDK. Mass dependency upgrade/VEX исключения не сделаны.

Для PDF.js upstream документирует `isEvalSupported:false` как workaround
([advisory](https://github.com/mozilla/pdf.js/security/advisories/GHSA-wgrm-67xf-hhpq)).
Этот существующий sole call и strict CSP проверены реальным PDF rendering test.
Policy exact ID/package/version/HIGH, hash-bound к app.js, review deadline 2027-02-07.
Изменение app.js/версии/ID/severity/срока снимает исключение; CRITICAL не подавляется.
Raw finding остаётся видимым. Maintained PDF.js upgrade с UMD->ESM — follow-up.

Lint: upstream-compatible golangci-lint 2.15.0 с существующим config дал **415**
findings на изолированном B6 snapshot; после contracts/test fixes осталось **406**.
Явный baseline содержит только их (9 resolved findings удалены из baseline).
Новые exact path/linter/message/source findings блокируют CI; полный отчёт retained.
Это incremental gate для legacy debt, **не PASS полного lint** и не утверждение,
что все существующие warnings ложные. Линтер/проверки не отключены.

## Фактическая локальная приёмка

Arch Linux, Docker 29.9.3, Compose 5.7.0. Время — wall-clock с compilation/cache
и параллельной нагрузкой; это не прогноз скорости GitHub runner.

| Проверка | Результат | Время |
|---|---|---:|
| official Go 1.27.3 unit `-mod=readonly ./...` | PASS, 219 top-level tests/seed groups | 23.21s |
| official Go race `-mod=readonly -race ./...` | PASS, 219 | 31.19s |
| vet обычный и integration tags | PASS | обычный warm run 0.36s; tagged отдельно без timing |
| полный PG16 integration + race | PASS, 100 integration + 4 cmd tests; позднее обновлённый cmd/app дополнительно PASS | 142.49s + cmd 5.36s |
| полный official Go PG17 integration + race | PASS, 100 integration + 6 cmd tests | 131.58s |
| 12 critical SQL regressions x3 | PASS, 36, без missing tests | 25.46s |
| HTTP/security/filesystem fault regressions | PASS в unit/race/integration группах | включено выше |
| B4/B5 Chromium HTTP fixtures | PASS, 15; **не backend E2E** | 13.05s |
| B7 real Go/PG17 Chromium E2E, prebuilt candidate | PASS, 3 сценария, real Web Locks barrier/PDF/TOTP | 39.75s |
| пять fuzz targets | PASS, 3s/target + compile overhead | 35.16s |
| новый scanner/lint evidence Python suite | PASS, 5 | <0.1s |
| B2 Python backup/Compose contracts | PASS, 11 | 0.17s |
| golangci-lint full config | **FAIL, 406 legacy findings** | — |
| lint baseline gate | PASS, 0 new; stale-report regression PASS | — |
| gofmt, mod verify/tidy, pin consistency | PASS | — |
| checksums/vendor + byte-identical Tailwind rebuild | PASS | — |
| final pinned container build | PASS | 25.21s |
| nonroot/read-only/caps, binary equality, image SBOM | PASS | 4.21s |
| production TLS/readiness/grants/XFF/paired backup restore SHA-256 | PASS, isolated fresh projects/volumes | 40.71s |
| dev Compose gate/upload/share/telemetry/shutdown | PASS | 9.17s |
| repeated local candidate build, binary/archive equality, SBOM/checksums | PASS; dirty dry-run only | 5.11s warm repeat |
| Go/module/image/browser vulnerability scans | **FAIL gate exit 10**, 4 blocking HIGH; scanner executions completed | 29.92s |
| actionlint YAML/static checks | PASS | — |
| git diff --check | PASS | — |
| remote GitHub Actions execution | **SKIP — remote GitHub Actions execution not verified**; uncommitted workflows не отправлялись | — |
| bundled CI Chromium / Firefox/Safari | SKIP локально: использован system Chromium; другие browsers вне обязательного scope | — |
| actual published release/registry push | SKIP, явно запрещено задачей; workflow тоже build-only | — |

Go.sum и версии Go dependencies сохранены; реальные `data/`, volumes и secrets не
затронуты. Backup/restore и migrations проверены на schema 12. Неизвестные/committed
blobs не удаляются; destructive fsck остаётся запрещён. B6 power-loss/XFS ограничения
остаются: process/fault-hook tests не являются настоящим обесточиванием.

Выполнена одна целевая самопроверка B7. Исправлены masking `docker save` pipeline,
stale lint evidence (с regression test), startup TCP readiness и CSP predicates
browser harness. Масштабного повторного security review, migration или изменения
upload/session/pagination/durability протоколов не было.

## Изменённые файлы исходного B7 (до B7.1)

- `.dockerignore`
- `.github/workflows/ci.yml`
- `.github/workflows/release.yml`
- `.github/workflows/security.yml`
- `.gitignore`
- `Dockerfile`
- `Makefile`
- `README.md`
- `assets/vendor.lock.json`
- `cmd/app/main.go`
- `cmd/app/main_test.go`
- `cmd/app/serve.go`
- `docker-compose.prod.yml`
- `docker-compose.yml`
- `docs/A02_DESIGN.md`
- `docs/B7_IMPLEMENTATION.md`
- `docs/DESIGN.md`
- `go.mod`
- `internal/database/doc.go`
- `internal/database/tx.go`
- `internal/files/doc.go`
- `internal/files/fuzz_test.go`
- `internal/files/handlers_download_test.go`
- `internal/files/service.go`
- `internal/httpapi/readiness_test.go`
- `internal/httpapi/router_test.go`
- `internal/httpx/deadlines_test.go`
- `internal/httpx/doc.go`
- `internal/httpx/download.go`
- `internal/httpx/download_test.go`
- `internal/httpx/fuzz_test.go`
- `internal/maintenance/doc.go`
- `internal/maintenance/upload_reconciler.go`
- `internal/storage/doc.go`
- `internal/storage/local_test.go`
- `internal/storage/storage.go`
- `internal/upload/fuzz_test.go`
- `internal/users/fuzz_test.go`
- `internal/web/handler.go`
- `internal/web/handler_test.go`
- `internal/web/static/vendor/README.md`
- `scripts/ci/actions.lock.json`
- `scripts/ci/assets.py`
- `scripts/ci/check.py`
- `scripts/ci/fuzz.py`
- `scripts/ci/image.py`
- `scripts/ci/images.lock.json`
- `scripts/ci/lint-baseline.json`
- `scripts/ci/lint.py`
- `scripts/ci/lint_test.py`
- `scripts/ci/release.py`
- `scripts/ci/scan.py`
- `scripts/ci/scan_test.py`
- `scripts/ci/test.py`
- `scripts/ci/tools.lock.json`
- `scripts/ci/tools.py`
- `scripts/ci/vulnerability-policy.json`
- `test/acceptance/b7_e2e.py`
- `test/acceptance/requirements.lock`
- `test/integration/b7_maintenance_test.go`
- `test/integration/harness_test.go`
