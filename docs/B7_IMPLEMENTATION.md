# B7 — A14/A20: CI, regression testing and reproducible release candidates

История B7 начата 2026-11-07 на `main` / `f91a709` (B6), с чистого дерева.
Текущее исправление CI — **2026-11-08**, ветка **b7-ci-security**, исходный HEAD **8bd38fc**,
draft PR **#1**. Рабочее дерево перед этим исправлением чистое. В рамках текущей
работы commit, push, merge, GitHub Release и registry publication не выполнялись.
Schema **12**, Docker pins/guard и security policy не менялись. Ниже описано
узкое исправление lifecycle heartbeat и acceptance fixtures.

**B7 остаётся BLOCKED.** Второй удалённый Actions run **42496292882** подтвердил
установку Docker **29.9.3**, Docker guard и Go unit/race/vet/lint job — **PASS**.
Остались четыре acceptance failures; изменения ниже ещё не запускались на runner.
Кроме них сохраняются три module HIGH из B7.3: **CVE-2026-41567**,
**CVE-2026-42306** (Docker module), **CVE-2026-32286** (pgproto3/v2).
Их graph-only статус не снимает блокировку test dependency audit.
PDF Chromium E2E ранее подтверждён на хосте: 1 test PASS, 6.261s, Chromium
156.0.8078.79. Это отдельный результат, не PASS текущего two-tab fixture.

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
