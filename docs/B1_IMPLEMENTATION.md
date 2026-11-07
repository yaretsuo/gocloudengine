# B1: HTTP deadlines и миграции

Проверенный HEAD до изменений: `98ceb17`. Пакет охватывает A05 и A17; A02 upload writer и его бюджеты не менялись.

## Реализация

- `DecodeJSON` ставит абсолютный read deadline через `http.ResponseController` до первого чтения. Deadline прерывает уже заблокированный socket read на HTTP/1 и HTTP/2. JSON остаётся ограниченным по размеру. Timeout возвращает безопасный `408 request_timeout`.
- `ServeDownload` сохраняет семантику `http.ServeContent` для GET, HEAD, Range и условных запросов. Общий hard budget — 12 часов, отдельный idle budget для каждого заблокированного network write — 30 секунд. Длительная передача может идти до hard budget, если запись продвигается. После отправки headers ошибка потока не превращается в JSON.
- `/me` использует 10-секундный metadata deadline. Отмена и deadline не классифицируются как внутренние ошибки: `408 request_cancelled` и `504 deadline_exceeded`. Обрезанный multipart возвращает validation error без внутренних деталей.
- Исправление P2 после review: `io.ErrUnexpectedEOF` переводится в `400 validation_error` только при чтении multipart input в receiver. Ошибка с той же причиной из journal/storage/finalizer сохраняет `500 internal_error` и внутренний журнал; handler больше не классифицирует её глобально. Правила T1/T2/T3 и cleanup не изменялись.
- `RequestLogger` получает только проверенный `user_id` через локальное состояние запроса. Access token в журнал не записывается.
- Исправление P1 после review: `golang-migrate v4.20.1` запускает `Driver.Lock` в goroutine и его `LockTimeout` не ждёт завершения этой goroutine. pgx/v5 выполняет `pg_advisory_lock` на закреплённой сессии с `context.Background()`; `WithInstance` берёт тот же lock при создании driver. Поэтому миграция получает отдельный пул, скопированный из pgx config вызывающего пула. До `WithInstance` для его сессий задаётся серверный `statement_timeout` не более 15 секунд и остатка deadline; перед `Driver.Lock` он уточняется по оставшемуся времени. После успешного lock на той же закреплённой сессии явно ставится 30 секунд для SQL миграций — `DEFAULT` вернул бы startup timeout 15 секунд. Драйвер pgx/v5 также ограничивает каждое выполнение migration SQL контекстом в 30 секунд. `lock_timeout` не прервал ожидание `pg_advisory_lock` в проверенном PostgreSQL 17, поэтому он не используется. Таймер `Migrate.lock` не может сработать раньше ответа PostgreSQL. `Migrate.Close()` закрывает source, driver и только этот выделенный пул. Общий `sql.DB` остаётся открытым.

## Критерии приёмки и проверки

| Критерий | Проверка |
|---|---|
| Медленный JSON body прерывается, включая blocked Read, на HTTP/1 и HTTP/2 | `TestSlowJSONBodyOnRealHTTP` |
| Медленный download освобождает handler на HTTP/1 и HTTP/2 | `TestSlowDownloadStopsOnRealHTTP` |
| Range и HEAD сохранены | `TestDownloadRangeAndHeadOnRealHTTP` |
| Cancel/deadline не раскрывают внутренние детали и не создают 500 log | `TestContextErrorsAreNotInternalErrors` |
| Access log содержит проверенный user_id без Bearer | `TestAccessLogGetsVerifiedIdentity` |
| Truncated multipart — 400 без файла в БД | `TestProductionTruncatedMultipartIsClientError` |
| Backend `io.ErrUnexpectedEOF` не становится 400; `primary_unknown` сохраняет pending journal и не пишет blob | `TestProductionAdmissionBeforeStorage/primary_unknown`, `TestBackendUnexpectedEOFIsLoggedAsInternalError` |
| Миграции используют изолированную схему и сохраняют caller-owned DB | `TestMigrationHelpersPreserveCallerDB` |
| После deadline в `pg_stat_activity` нет ожидающего advisory lock; после release первой сессии третья получает его при открытом общем DB | `TestMigrationLockDeadlineCannotAcquireLater` (4 повторения, без sleep-based проверки) |
| Migration SQL ждёт table lock более 15 секунд, затем успешно завершается за пределами lock budget без dirty state | `TestMigrationSQLCanOutlastAdvisoryLockBudget` |
| Успех, SQL failure, dirty version, отмена и ресурсы | `TestMigrationSQLFailureDirtyAndResources`, `TestMigrationHelpersPreserveCallerDB` |
| Shutdown ждёт handlers и jobs | существующий `TestManagedShutdownInterruptsAndJoinsHandlersAndJobs` |
| A02 upload protocol не регрессировал | полный integration suite, включая HTTP/1, TLS HTTP/2, fault и recovery tests |

Проверки выполнялись с `GOTOOLCHAIN=local`, `GOPROXY=off`, `GOSUMDB=off`, отдельными `GOMODCACHE` и `GOCACHE` в `/tmp`. Зависимости были предварительно загружены во временный cache. HTTP и Testcontainers тесты запускались вне sandbox из-за запрета loopback/Docker в sandbox.

| Команда | Результат |
|---|---|
| `go test -mod=readonly ./...` | PASS |
| `go test -mod=readonly -race -count=1 ./...` | PASS |
| `go vet -mod=readonly ./...` и `go vet -mod=readonly -tags=integration ./...` | PASS |
| `go test -mod=readonly -tags=integration ./test/integration/... ./cmd/app` | PASS |
| PostgreSQL 17: целевые lock, длительный SQL, SQL failure и resource tests после последнего исправления P1 | PASS |
| PostgreSQL 17: полный integration suite после последнего исправления P1 | PASS |
| `git diff --check` | PASS |

## Ограничения

- Ожидание advisory lock ограничено серверным `statement_timeout` не более 15 секунд и остатка deadline. Простая отмена context без deadline может ожидать до 15 секунд: pgx driver не принимает context в `Lock`. После успешного lock серверный `statement_timeout` и клиентский timeout драйвера для migration SQL составляют по 30 секунд; SQL нельзя считать мгновенно прерываемым. После SQL failure оператор должен проверить `schema_migrations.dirty` перед повтором.
- 12-часовой hard budget download — верхняя граница одной передачи; для более медленных легитимных каналов потребуется измеренная настройка политики. Idle budget прерывает заблокированный write, а не гарантирует минимальную скорость потока.
- HTTP deadline нельзя обеспечить через `ResponseController` у стороннего `ResponseWriter`, который не поддерживает `SetReadDeadline`/`SetWriteDeadline` и не реализует `Unwrap`. Production middleware этого проекта реализует `Unwrap`; реальные HTTP/1 и HTTP/2 пути проверены.
