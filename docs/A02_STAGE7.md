# A02, этап 7/7: общая приёмка и rollout

Дата: 2026-11-04. Исходный HEAD: `b1e0e19d23305c9ae4a0edeff32574c62a33b653`; перед изменениями `git status --short` был пуст. Этапы 1–6 и исправление rate limiter находились в этом commit. Commit/push в этой работе не выполнялись.

**Статус:** production composition подключена; локальная acceptance matrix, включая реальные PostgreSQL 16/17 и Compose, прошла. `UPLOAD_ROLLOUT_ENABLED=false` остаётся значением по умолчанию. Ни production deploy, ни production migration/backup/rollback не выполнялись. A02 не объявляется безусловно завершённой для пользовательского сервера: внешний gate приёмки storage/ingress/capacity и остановки старых binaries должен подтвердить оператор.

Изучены целиком A02_DESIGN, отчёты этапов 4–6, IMPROVEMENT_PLAN и реализации journal, storage, receiver, finalizer, reconciler, HTTP/CLI и lifecycle. Описания «сейчас» в исходном design/audit относятся к их историческим commits; ниже зафиксирован фактический новый граф.

## Карта writers и entry points

| Область | Реальный путь и граница безопасности |
|---|---|
| HTTP writer | `POST /api/v1/files` → RequireAuth → files.Handler.Upload → Service.UploadHTTP → upload.Pipeline → Receiver → journal T1/confirmation → PutUpload → Finalizer T2/T3 |
| Web UI | Использует тот же API; отдельного web storage writer нет. Query `folder_id`, multipart `file`, JSON/error envelope, 201/Location и file response сохранены |
| Service writer | Service.Upload делегирует Pipeline.Upload. Новый server-generated operation/file/key для каждого вызова. Это интерфейс для доверенных in-process readers; HTTP использует исключительно interruptible UploadHTTP |
| Старый service path | Прямые Storage.Put + INSERT files + compensation удалены. Без injected writer service отвечает 503. Размер writer проверяется относительно прежнего service limit; handler сохраняет outer request bound |
| Низкий уровень | Local.Put и repository.CreateFile остаются инструментами legacy fixtures/хранения. Их вызовов из production upload entry points больше нет. Health создаёт только собственный probe, не пользовательский blob |
| Final storage | `STORAGE_ROOT/objects/aa/bb/<uuid>`; атомарный no-overwrite hard link, имена/keys не переиспользуются |
| Staging | `.tmp/uploads/<operation UUID>/<полный key с _>/<attempt UUID>`. Собственная попытка удаляет только свой temp; пустые директории удаляются os.Remove. Legacy `.tmp/*` сохраняется |
| Upload cleanup | Reconciler: due hints без row locks → fresh primary transaction users → operation → confirmed aborted/no references → release locks → DeleteUpload(temp+final) → отдельный bookkeeping transaction |
| Retention | Старый janitor отдельно удаляет только expired trash/files rows. Committed journal остаётся; replay после purge не создаёт файл. Этот путь не заменён upload cleanup |
| fsck | CLI и Inspector по-прежнему отклоняют destructive scan до I/O. Read-only audit доступен; journal/legacy orphans не удаляются по snapshot/возрасту |
| CleanupTemp | Совместимый no-op для всех temp, включая legacy. Mtime-only bypass полностью закрыт; janitor его не вызывает |
| Startup | Config → DB/storage → при gate-on clean schema **9**/primary → capacity-bound journal → Pipeline/reconciler → listener → managed jobs/HTTP |
| Shutdown | Stop admission → stop accepting → cancel workers → HTTP grace → cancel/Close при timeout → join handlers, включая bounded T3, и jobs → close storage/DB |
| Migrations | 000001–000009; 000008 добавляет journal/nullable unique FK, 000009 — retry counters/schedule/index. Новых SQL migrations в этапе 7 нет |
| Rollback CLI | `migrate down/reset` отклоняются при непустом upload journal. Library down helpers проверяются только в disposable schema; writers должны быть остановлены до проверки |
| Harness | Настоящий router и Pipeline, HTTP/1 и TLS HTTP/2, PostgreSQL 16/17, изолированные schemas/TempDir, controlled executor/pgwire faults и дочерние crash-processes |

Зависимость files → upload создала бы import cycle: upload уже использует files models/repository. Вместо обхода используется небольшой `files.UploadWriter`, injected в composition root. Возможность старого fallback не сохранена.

## Интеграционные решения

Receiver удерживает body lifetime через finalization. EOF выбранного multipart.Part не равен raw HTTP EOF: bounded остаток запроса дочитывается **в data phase перед fsync/publish**, через EOF reader. Это не даёт успешному медленному publish расходовать уже истёкший data deadline и не оставляет parsing/idle timer вооружённым во время T2. Игнорируемые дополнительные multipart fields по-прежнему разрешены в пределах общего byte/time budget. После raw EOF deadline снимается; Close не отменяет успешный HTTP/1 request context. Это проверяется отдельно с trailing fields и медленным publish на HTTP/1 и HTTP/2.

Sniff/hash/size вычисляются потоково; прежняя MIME extension fallback сохранена и используется одинаково при записи и повторной верификации. Неизменяемый final blob повторно хешируется вне SQL locks. T2 повторяет state/expiry/quota/folder/content checks и атомарно фиксирует file + committed; условный UPDATE снова использует clock_timestamp(). T3 имеет независимый bounded context/connection к primary и сериализуется с живой T2.

На ошибке Put публикация не считается отсутствующей. Pipeline делает bounded Cancel; самостоятельного Delete в HTTP/service flow нет даже после aborted. Уборку выполняет worker после собственного свежего подтверждения. Ошибка T2 разрешается Finalizer через T3; unknown сохраняет bytes и не возвращает 201. Подтверждённый committed возвращается с file только при живом исходном request context. Отмена запроса после COMMIT не удаляет blob и не даёт ложного HTTP success.

Receiver возвращает исходную ошибку completion callback. Это отдельно проверено unit regression и настоящим HTTP/PostgreSQL: изменение quota после staging даёт 413/`quota_exceeded`, finalize timeout с подтверждённым rollback — 408/`request_timeout`. Ошибка не подменяется общим 500; SQL terminal state и сохранность blob также проверяются.

Service и HTTP API не принимают operation ID клиента. Повтор finalize по внутреннему ID возвращает исторический terminal результат, без повторного Put/INSERT и без resurrection. Новый независимый HTTP retry может создать второй файл: client idempotency API не добавлен.

## Конфигурация и budgets

Полный образец — [.env.example](../.env.example). Значения — профиль для измерения, не доказательство поведения чужой FS/proxy.

| Настройка | Default / правило |
|---|---|
| UPLOAD_ROLLOUT_ENABLED | false; включает **и** новый writer, **и** production reconciler. Gate-off даёт 503 без legacy fallback |
| UPLOAD_JOURNAL_MAX_BYTES | 0; gate-on требует положительный операторский budget |
| MAX_UPLOAD_BYTES | 1 GiB, сохранён прежний максимум B |
| UPLOAD_MIN_BYTES_PER_SECOND | 131072, R_min для расчёта конечного времени максимального файла |
| UPLOAD_ALLOWED_PAUSES / IDLE_TIMEOUT | 2m / 1m; hard allowance и максимальный idle Read — разные ограничения |
| UPLOAD_PUBLISH_MARGIN / FINALIZE_MARGIN | 2m / 15s; finalize включает полный повторный hash + SQL, поэтому измерять на целевой FS |
| UPLOAD_SAFETY_MARGIN / ADMISSION_TIMEOUT / RESOLUTION_TIMEOUT | 1m / 10s / 5s |
| UPLOAD_INGRESS_IDLE_TIMEOUT / HARD_TIMEOUT | 0 = direct/no declared ingress; при указании проверяются >= local idle / computed request budget |
| UPLOAD_RECONCILE_BATCH / CONCURRENCY / RATE | 100 / 4 / 20 tasks/s, shared burst=1; прежний worker acknowledgement protocol сохранён |
| UPLOAD_RECONCILE_PASS/SQL/IO_TIMEOUT | 1m / 5s / 30s |
| UPLOAD_RECONCILE_HEARTBEAT / INTERVAL / OVERDUE_AFTER | 1s / 1s / 1h |
| UPLOAD_CLEANUP_RECHECKS | 1m,5m,30m,6h,24h; configurable positive nondecreasing intervals с microsecond precision и обязательным daily tail <=24h |
| UPLOAD_TOMBSTONE_RETENTION | только infinite; finite retention отклоняется. Прекращения rechecks после missing нет |
| Error backoff | прежние 1m → exponential → максимум 1h; success сбрасывает последовательные ошибки |
| UPLOAD_METRICS_INTERVAL | 30s; агрегированные runtime metrics в structured log sink |
| SHUTDOWN_TIMEOUT / APP_STOP_GRACE_PERIOD | 15s / Compose 1m; при заданном stop grace проверяется запас на shutdown + T3 + max(worker SQL,IO) + 5s |

В D_operation дополнительно включён `ceil(4 MiB/R_min)` для multipart remainder после file. Формула: transfer(B) + transfer(slack) + pauses + publish + finalize + safety. Для default это **8539s**. Parsing = transfer(slack) + pauses = **152s**; request hard = parsing + admission + operation + resolution = **8706s** (2h25m06s). Ни heartbeat, ни retries не продлевают immutable expires_at. Новые byte/concurrency reservations A04 не введены.

Ingress должен поддерживать этот hard budget и idle progress, не буферизовать весь upload в обход приложения и иметь подходящий body limit. Нулевые declared ingress limits не являются автоматической проверкой proxy: при его наличии оператор обязан указать и проверить реальные значения. Production listener остаётся HTTP/1; HTTP/2 совместимость проверяется реальным TLS HTTP/2 server и применима к соответствующему ingress/backend transport. Общая TLS/proxy-hardening задача A07 не подменяется этим этапом.

Journal capacity проверяется на primary внутри T1 после users lock, под общим capacity advisory xact lock, до operations INSERT. Учитывается pg_total_relation_size с индексами/TOAST. Threshold может превыситься на одну admission/page allocation; это не hard disk reservation. Оставлять измеренный headroom для indexes, updates, WAL и backups. При exhaustion новые admissions отклоняются, существующий journal не GC-ится. Бюджет staging/диска остаётся A04; он не следует из финальной quota.

## Lifecycle и observability

Worker создаётся/стартует только после валидной конфигурации и готовой schema 9/primary. `/readyz` при gate-on также проверяет upload primary/schema; `/healthz` остаётся liveness. Session advisory lock на закреплённом connection предотвращает конкуренцию coordinators на одной DB/shared blob namespace. После leadership loss старое I/O может закончиться рядом с новым лидером: Delete идемпотентен, state fencing сохранён. Один и тот же DB с разными несогласованными local blob trees не является поддерживаемым shared backend.

Managed lifecycle применяется и к существующему retention janitor: при bind failure jobs не запускаются, при остановке все handlers/jobs join-ятся до закрытия зависимостей. Signal/HTTP grace не ограничивает T3 старым cancelled context. Неустранимо зависший filesystem syscall может задержать join; принудительное закрытие DB/storage под живой задачей не используется. Внешний SIGKILL остаётся crash с journal recovery, а не power-loss гарантией.

Structured `upload outcome` содержит request ID, server operation/file IDs и исход, без body/name/key/credentials/capability URL. Periodic `upload metrics` действительно подключён в production lifecycle; log collector может экспортировать его в telemetry. Метрики не добавляют новый публичный HTTP API:

- Pipeline: Active, Started, PendingConfirmed, Committed, Aborted, Unknown, Rejected, Errors; DB/FS/finalize accumulated latency. Unknown — событие знания процесса, не SQL state; подтверждённо отсутствующая admission считается Rejected.
- Reconciler: Leading, Passes/PassErrors/Skipped, Attempts/Errors, Expired/Cleanups/LeadershipLosses/ReappearedObjects, SQL/IO calls/latency; Journal rows/bytes и pending/committed/aborted counts, due backlog, lag/overdue, SampledAt.
- Duration JSON values — nanoseconds. Storage Put latency включает streaming wait; это не отдельный kernel I/O histogram. Counters локальны процессу, SQL rechecks/attempts долговечны. ReappearedObjects считает обнаруженные final blobs после успешных rechecks.
- Alert на Unknown, рост backlog/lag/overdue, cleanup errors/leadership churn, stale SampledAt, приближение Journal.Bytes к budget, disk/inode/WAL headroom. Exact journal gauges делают bounded aggregate scan; их стоимость на большом N требует capacity rehearsal.

## Локальная acceptance checklist

- [x] 201/Location → files + committed → download/hash/share на реальном HTTP/1 и HTTP/2; legacy NULL operation_id читается и расшаривается.
- [x] T1 commit-response error разрешается тем же ID; rollback/недоступное confirmation запрещают первый Put.
- [x] T2 rollback, executor committed+EOF, настоящий pgwire COMMIT EOF, timeout обоих исходов; unknown не инициирует Delete.
- [x] Отмена реального HTTP request после Put и после T2 COMMIT на HTTP/1 и HTTP/2; bytes сохраняются, cancelled client не получает ложный success.
- [x] Настоящий HTTP child-process crash после Put до T2 и после committed до response; restart cleaner и download/share committed.
- [x] Multipart до T1, trailing fields, slow-valid chunks, blocked Read, hard/idle timeout, oversize, reader/storage errors; медленный publish после data phase.
- [x] Прежние PostgreSQL folder/quota/expiry/replay/race suites; no active file in deleted folder; no resurrection после soft-delete/purge.
- [x] Late writer после нескольких missing checks, repeated cleanup, bookkeeping failure/unknown COMMIT, multiple workers, rate/concurrency, leadership loss, invariant violation, failing-key starvation.
- [x] Real production composition: gate-off отказ, gate-on writer + **автоматически** запущенный worker, отсутствие startup до migrations, graceful join и освобождение coordinator lock.
- [x] Migration 9 → 8 → 7 → 9 на пустом disposable journal; legacy row сохранена. CLI guard запрещает rollback непустого journal.
- [x] Quiescent pg_dump + копия всего blob tree → DROP/restore только тестовой schema → восстановленные journal/files/shares → HTTP download/share → recovery pending/aborted → read-only fsck.
- [x] Retention purge удаляет expired trash, сохраняет committed journal и запрет replay. Online fsck/CleanupTemp не обходят upload protocol.
- [x] Изолированная Compose-репетиция: текущий Dockerfile, migrate/up, nonroot volume, gate switching, 201/download/share, metrics, healthcheck, shutdown, rollback-to-gate-off и отказ destructive migration. Настоящий .env/production volumes не использованы.
- [ ] Подтверждение оператором целевых production storage/ingress budgets, journal/day capacity и отсутствия старых binaries. **До этого gate оставить false.**
- [ ] Production backup/deploy/restore/rollback: намеренно не выполнялись; инструкции ниже.

## Выполненные команды и результаты

Использованы уже доступные Go modules/toolchain; go.mod/go.sum не менялись. Offline flags относятся к локальным Go checks, не к рекомендациям release supply chain:

```bash
export GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off
export GOCACHE=/tmp/gocloudengine-audit-cache
go test -mod=readonly ./...
go test -mod=readonly -race ./...
go vet -mod=readonly ./...
go vet -mod=readonly -tags=integration ./...
git diff --check
GOCLOUD_TEST_POSTGRES_IMAGE=postgres:17-alpine go test -mod=readonly -race -count=1 -tags=integration ./test/integration/... ./cmd/app
GOCLOUD_TEST_POSTGRES_IMAGE=postgres:16-alpine go test -mod=readonly -race -count=1 -tags=integration ./test/integration/... ./cmd/app
GOCLOUD_TEST_POSTGRES_IMAGE=postgres:16-alpine go test -mod=readonly -count=1 -tags=integration ./test/integration/... -run '^TestPostgresVersion$' -v
GOCLOUD_TEST_POSTGRES_IMAGE=postgres:17-alpine go test -mod=readonly -race -count=1 -tags=integration ./test/integration/... -run 'TestProductionHTTPCrashRestart|TestPostgresVersion' -v
GOCLOUD_TEST_POSTGRES_IMAGE=postgres:17-alpine GOCLOUD_ACCEPTANCE_BYTES=1073741824 go test -mod=readonly -count=1 -tags=integration ./test/integration/... -run '^$' -bench '^BenchmarkProductionHTTPUpload$' -benchtime=1x -benchmem
docker build -t gocloudengine:a02-stage7-test .
docker compose --env-file /tmp/gocloudengine-stage7-empty.env -f docker-compose.yml config --no-env-resolution --quiet
python3 test/acceptance/compose_smoke.py --image gocloudengine:a02-stage7-test
```

Runtime commands требовали разрешённого запуска вне sandbox: внутри запрещены listening sockets/Docker socket. Это ограничение не выдаётся за успешный тест. Compose script создаёт только уникальный `gce-a02-test-*` project/свежие volumes и случайный loopback port, использует временный env, finally удаляет только этот project/volumes; secrets/body не печатает. Dockerfile собран с cached dependencies. Тестовый image остаётся локально, push не выполнялся.

| Проверка | Фактический результат |
|---|---|
| Go | go1.27.3-X:nodwarf5 linux/amd64 |
| Unit/race/vet/diff | PASS |
| PostgreSQL 17 | Реальная 17.11 x86_64 Alpine; full integration/fault `-race -count=1` PASS: test/integration 65.611s, cmd/app 4.313s |
| PostgreSQL 16 | Реальная 16.15 x86_64 Alpine; full integration/fault `-race -count=1` PASS: test/integration 65.592s, cmd/app 4.222s |
| Docker | Server 29.9.2; Compose 5.7.0; distroless nonroot build PASS |
| Compose | PASS на окончательном image `35b2bf7ce4b6`: gate, migrations, nonroot storage, upload/download/share, telemetry, healthcheck, graceful shutdown, rollback guard |
| 1 GiB HTTP streaming, PostgreSQL17 | PASS: 3.829s, 280.45 MB/s, finalize 691.9ms, storage phase 3281ms, 1,477,296 B/op Go allocations |

1 GiB измерен на локальном `/tmp` **tmpfs**, AMD Ryzen 5 5500, одним запросом, без race instrumentation benchmark. Это подтверждает ограниченные Go allocations/полный default размер и локальный finalize budget, а не скорость/долговечность production диска или многочасовую slow-link нагрузку. Предыдущий замер: 3.539s/finalize706ms. Первый full matrix запуск обеих majors обнаружил несогласованную quota-test fixture (service 1MiB/writer4MiB); проверка лимитов её отклонила. Fixture исправлена на 1MiB; последующие полные suites обеих majors прошли, включая финальное исправление передачи completion error. Это не замаскировано успешной compilation.

## Rollout: инструкция, не выполненный production deploy

1. Выбрать окно обслуживания. Закрыть ingress для **всех изменяющих операций**, остановить все app/maintenance/cron/fsck процессы. Дождаться завершения либо прекратить старые writers и их process trees; одной остановки ingress недостаточно для paused writer. Старые binaries убрать из расписаний и исключить повторный запуск. Mixed-version deployment не считается безопасным.
2. Зафиксировать recovery point. Создать **один quiescent bundle**: полный PostgreSQL dump со schema_migrations, upload_operations, files/users/folders/shares и auth tables; полная копия STORAGE_ROOT, включая objects и .tmp. Сохранить schema/app/PG versions, bundle ID, journal counts/bytes, filesystem namespace, timestamps/checksums в manifest. WAL/FS snapshot без согласованного barrier не заменяет эту пару.
3. Для dump использовать защищённые libpq service/pass files, не URL с паролем в argv/logs. Например, с заранее настроенными PGSERVICE/PGPASSFILE: `pg_dump --format=custom --file="$BUNDLE/database.dump"`; сохранить tree с ownership/permissions (`tar --acls --xattrs --numeric-owner -C "$STORAGE_ROOT" -cpf "$BUNDLE/blobs.tar" .`), затем SHA256 обоих artifacts. Эти команды здесь не запускались на production.
4. На копии проверить restore bundle, migration/time/locks/capacity и доступность чтения/share. Применить additive migrations до **9, dirty=false** отдельной migration role. В serve auto-migration отсутствует. Подготовить runtime grants на journal/schema version/locks, общий primary endpoint и один согласованный blob namespace.
5. Заменить **все** app/maintenance binaries. Пока gate=false, writer не может использовать старый path. Проверить read/download/share и read-only fsck; legacy/untracked только report. Gate-off не является общим read-only режимом: retention/auth/metadata jobs существуют, поэтому для backup/restore продолжать держать fleet остановленным до валидации пары.
6. Измерить B/R_min/pauses/idle, publish/fsync и повторное чтение B + SQL. Настроить finalize margin, ingress idle/hard/body/buffering, stop grace. Измерить journal bytes/index/WAL и N rechecks/day с headroom; задать UPLOAD_JOURNAL_MAX_BYTES. Не уменьшать retention tombstones ради места. Общие staging/concurrency reservations остаются отдельной A04.
7. После операторской checklist установить UPLOAD_ROLLOUT_ENABLED=true и стартовать согласованный fleet. Проверить startup log flag, schema/primary `/readyz`, real 201/Location → download/share, журнал committed, автоматическую уборку тестовой abandoned операции, telemetry freshness/leader/backlog/error counters. Зафиксировать результат в change record.
8. Открывать трафик только после этих проверок. При Unknown/DB loss оставить данные и дать bounded resolution/retry; не запускать destructive fsck, не чистить .tmp по mtime и не переписывать key вручную.

## Rollback и восстановление

1. Снова закрыть mutations/новые uploads и остановить writers/workers; дождаться handlers/T3 либо остановить process trees. Снять новую согласованную DB/blob пару перед изменениями.
2. Безопасный ограниченный rollback — **тот же совместимый binary** с gate=false; journal/schema/blobs сохраняются, read/download/share доступны. Нельзя вернуть b1e0e19 или более старый server и полагаться на новый env flag: старый binary его не знает и снова запустит legacy writer.
3. После появления operations **не выполнять down/reset**, не удалять journal/nullable FK/constraints/indexes и не возвращать старые janitor/fsck/CleanupTemp. CLI дополнительно блокирует rollback непустого journal. Для emergency code rollback нужен отдельный совместимый patch с теми же guards/protocol, а не старый dangerous path.
4. Для restore остановить весь fleet, восстановить **обе части одного bundle** в пустое target окружение, сохранить ownership UID/GID и keys. Не подставлять старую БД к более новым blobs и не запускать автоматическую уборку поверх непроверенной пары. Rollback на старый recovery point теряет последующие изменения по согласованному RPO; это административный restore, не upload compensation.
5. Пока worker/writers остановлены: проверить manifest/hashes/schema9, files ↔ blob size/SHA256, чтение и shares/legacy NULL, tombstones/pending/aborted. Read-only fsck не восстанавливает отсутствующие bytes. Только после валидации пары повторить rollout gate; восстановленные expired pending отменяются, не финализируются автоматически.

## Изменённые файлы и оставшиеся границы

- Runtime/composition: [serve.go](../cmd/app/serve.go), [lifecycle.go](../cmd/app/lifecycle.go), [router.go](../internal/httpapi/router.go), [config.go](../internal/config/config.go), [docker-compose.yml](../docker-compose.yml), [.env.example](../.env.example).
- Upload: [pipeline.go](../internal/upload/pipeline.go), [receiver.go](../internal/upload/receiver.go), [body policy](../internal/upload/policy.go), [finalizer.go](../internal/upload/finalizer.go), [readiness.go](../internal/upload/readiness.go), [service.go](../internal/files/service.go), [handlers.go](../internal/files/handlers.go), journal capacity/admission/reconciliation repository files.
- Safety/observability: [upload_reconciler.go](../internal/maintenance/upload_reconciler.go), [local.go](../internal/storage/local.go), [storage contract](../internal/storage/storage.go), [fsck guard](../internal/maintenance/fsck.go), [CLI fsck](../cmd/app/fsck.go), [migration guard](../internal/database/upload_rollback.go), [CLI migrate](../cmd/app/migrate.go).
- Tests: lifecycle/unit/config/recheck validation, receiver completion-error regression; [production E2E](../test/integration/upload_production_test.go), [admission](../test/integration/upload_admission_http_test.go), [cancellation](../test/integration/upload_cancel_test.go), [HTTP budgets](../test/integration/upload_http_deadlines_test.go), [HTTP crash](../test/integration/upload_http_crash_test.go), [paired restore/migrations](../test/integration/upload_restore_test.go), [1GiB benchmark](../test/integration/upload_benchmark_test.go), [production serve](../cmd/app/serve_integration_test.go), [Compose rehearsal](../test/acceptance/compose_smoke.py), harness/version and прежние commit/quota tests adapted to journaled writer. Старые fake-repository upload tests больше не проверяют удалённую реализацию: fail-closed unit test и реальные PostgreSQL `TestProductionUploadContracts`/fault tests проверяют новый путь, лимиты, MIME, ошибки и целостность.
- Docs: [README](../README.md), этот отчёт. go.mod/go.sum и SQL migrations не изменены.

Полный список изменённых/добавленных файлов:

```text
.env.example
README.md
cmd/app/fsck.go
cmd/app/lifecycle.go
cmd/app/lifecycle_test.go
cmd/app/migrate.go
cmd/app/serve.go
cmd/app/serve_integration_test.go
docker-compose.yml
docs/A02_STAGE7.md
internal/config/config.go
internal/config/upload_test.go
internal/database/upload_rollback.go
internal/files/handlers.go
internal/files/service.go
internal/files/service_test.go
internal/files/upload_admission.go
internal/files/upload_operations.go
internal/files/upload_reconciliation.go
internal/files/upload_reconciliation_test.go
internal/httpapi/router.go
internal/maintenance/fsck.go
internal/maintenance/upload_reconciler.go
internal/storage/local.go
internal/storage/local_test.go
internal/storage/storage.go
internal/upload/finalizer.go
internal/upload/pipeline.go
internal/upload/policy.go
internal/upload/policy_test.go
internal/upload/readiness.go
internal/upload/receiver.go
internal/upload/receiver_test.go
test/acceptance/compose_smoke.py
test/integration/harness_test.go
test/integration/postgres_version_test.go
test/integration/upload_admission_http_test.go
test/integration/upload_benchmark_test.go
test/integration/upload_cancel_test.go
test/integration/upload_commit_guard_test.go
test/integration/upload_finalize_test.go
test/integration/upload_http_crash_test.go
test/integration/upload_http_deadlines_test.go
test/integration/upload_production_test.go
test/integration/upload_restore_test.go
```

Не проверены production FS/ingress/LB/million-row journal profile, длительная насыщенная нагрузка, реальный fleet stop/deploy, standby promotion/split-brain, HA/WAL failover, TLS до PostgreSQL и power-loss/storage-device failure. Они не выдаются за executor/pgwire/crash тесты. Общие A03/A04/A05/A13 не объявлены исправленными: online legacy GC/storage fencing, reservations, общая HTTP защита и durability остаются отдельными задачами. Tombstones хранятся бесконечно; independent HTTP retries могут дублировать файл; uninterruptible FS syscall ограничивает graceful shutdown. Эти границы требуют operator acceptance; gate по умолчанию остаётся false.
