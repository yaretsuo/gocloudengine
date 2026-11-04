# A02, этап 6/7: reconciler и повторная уборка

Перед началом рабочее дерево было чистым; этап 5 закоммичен в `bd3ee56`. Реализован отдельный opt-in `maintenance.UploadReconciler` с `Run`/`RunOnce`. Он не подключён в cmd/app или существующий janitor. Production upload, HTTP API, fsck, CleanupTemp, A03/A04/A13 не изменены. Этап 7 не выполнялся; A02 в целом не объявляется завершённой.

Изменённые/добавленные файлы:

- [Миграция up](../internal/database/migrations/000009_upload_reconciliation.up.sql) и [down](../internal/database/migrations/000009_upload_reconciliation.down.sql): дополнительные retry-поля и индекс.
- [Repository](../internal/files/upload_reconciliation.go) и [unit tests расписания](../internal/files/upload_reconciliation_test.go).
- [Coordinator](../internal/maintenance/upload_coordinator.go), [worker](../internal/maintenance/upload_reconciler.go), [unit tests policy](../internal/maintenance/upload_reconciler_test.go).
- [PostgreSQL/storage tests и benchmark](../test/integration/upload_reconciler_test.go), [wire fault tests](../test/integration/upload_reconciler_wire_test.go).
- [Integration harness](../test/integration/harness_test.go): дочерний crash-process использует контейнер/schema родителя; [migration tests](../test/integration/upload_operations_test.go): версия 9 и новые CHECK constraints.
- Этот отчёт, `docs/A02_STAGE6.md`.

## Протокол

Выборка по частичным индексам не берёт row locks. Кандидаты — только подсказки. Каждая операция repository использует существующий `WithResolutionTx`: новое подключение/READ COMMITTED, проверка primary, users → upload_operations. Storage I/O отсутствует внутри этих транзакций.

1. Для expired pending: перечитать состояние и актуальный `clock_timestamp()` после locks, проверить отсутствие files references по operation ID/file ID/key. Abort с `expiredOnly=true` повторяет условие expiry в UPDATE. При ошибке, включая неизвестный COMMIT, **не обращаться к storage**. Можно только записать backoff в новой транзакции; если исход уже terminal, она не меняет его.
2. Для aborted: отдельный `PrepareUploadCleanup` подтверждает persisted aborted и отсутствие всех files references, включая trash/legacy. Ticket доступен только после успешного COMMIT. Даже если faulty executor вернул identity вместе с ошибкой, storage не вызывается. Ошибка подтверждения получает отдельный безопасный retry, без передачи identity.
3. После освобождения SQL locks: Stat final key для диагностики и идемпотентный DeleteUpload, который удаляет temp + final по неизменяемой identity. Missing считается успехом. При ошибке Stat удаление не начинается. Проверка ключа и identity выполняется до I/O.
4. Bookkeeping — новая короткая транзакция после I/O. Записываются last_checked_at, счётчики, фиксированный error code и следующий срок. CAS по номеру попытки не позволяет устаревшему ticket перезаписать результат нового лидера. Ошибка/неизвестный COMMIT bookkeeping не забывает tombstone: повтор Delete безопасен.

Согласованность всё ещё требует соблюдения upload protocol всеми writers. Произвольный внешний SQL writer не должен добавлять files reference к aborted key после подтверждения. Найденная reference запрещает cleanup и даёт ошибку/повтор; worker не «исправляет» её удалением bytes. Committed никогда не передаётся upload cleanup, в том числе когда T2 завершилась во время ожидания recovery locks.

## Расписание и бессрочные tombstones

После успешного прохода, включая missing: 1m → 5m → 30m → 6h → 24h, далее ежедневно без окончания. `cleanup_rechecks` — успешные проверки, `cleanup_attempts` — завершённые попытки, `cleanup_failures` — последовательные ошибки, сбрасываемые успехом. Ошибки: 1m → 2m → 4m → 8m → 16m → 32m → 1h, затем максимум 1h. Ошибки подтверждения также учитываются как неуспешная попытка.

Миграция 000009 добавляет `cleanup_failures`, `reconcile_next_at`, `reconcile_failures` и partial expression index для очереди pending. Pending retry использует GREATEST(expires_at,reconcile_next_at): backoff не изменяет immutable expires_at и не заполняет cleanup_next_at до aborted. Это сохраняет паузу повторов после restart. Если БД недоступна и не позволяет записать backoff, строка остаётся due; keyset cursor всё равно продвигается. `Run` применяет отдельный 1m..1h backoff при ошибке инфраструктуры без обработанных задач; ошибка одного key не замедляет целиком остальные проходы.

Ни один путь worker не удаляет journal rows, не устанавливает cleaned=true и не прекращает rechecks после missing. Поздний writer может опубликовать после нескольких успешных проверок и после restart cleaner. Следующая due-проверка удалит объект; финализация aborted запрещена. Journal grows indefinitely: capacity решается эксплуатационными лимитами/будущим fencing, не удалением tombstones. Политика A04 этим этапом не реализуется.

## Scheduler и лидерство

Все параметры обязательны в `UploadReconcilePolicy`: Batch, Concurrency, RatePerSecond, PassTimeout, SQLTimeout, IOTimeout, Heartbeat, Interval, OverdueAfter. Начальная точка настройки из design — batch 100, concurrency 4; значения остальных бюджетов требуют измерений до rollout. Constructor отвергает нулевые/невалидные лимиты, бесконечный/NaN rate и heartbeat без возможности проверки внутри pass.

Batch — общий предел задач двух очередей, а не отдельный предел каждой. Pending и aborted чередуются; если одна очередь пуста, бюджет используется второй. Сортировка (due_at,id) и keyset cursor обеспечивают продвижение после неуспешного bookkeeping. Фиксированный DB-time cutoff одного цикла не позволяет потоку новых записей бесконечно отодвигать его окончание. Следующий цикл снова начинает с oldest due. Курсоры локальны worker; устойчивый backoff хранится в PostgreSQL. При непрерывной перегрузке или непрерывных рестартах фиксированный срок обслуживания не обещается.

Один coordinator на database удерживает session advisory lock `0x47435550` на закреплённом `*sql.Conn` до конца pass. Pin не возвращается в pool с неизвестным состоянием lock: неуспешный unlock приводит к физическому discard через driver.ErrBadConn. Heartbeat проверяет наличие собственного lock/primary на том же соединении. Потеря session отменяет dispatch/cooperative tasks; новый coordinator может работать, пока старый filesystem syscall ещё заканчивается. Такие дубли Delete допустимы; право финализации ограничено terminal state, а не advisory lock.

На одном worker RunOnce защищён atomic guard; Run ждёт завершения pass и затем интервал, без накапливающихся ticks. Rate limiter имеет burst=1 и сохраняется между passes одного worker. Это бюджет задач/секунду, не лимит каждого FS syscall. После смены лидера limiter начинается заново; глобального долговечного rate ledger нет. Требуется pool с запасом на pin + рабочие транзакции. Filesystem syscall нельзя принудительно прервать context: если он завис, старый pass ждёт окончания и не запускает новый поверх себя. Устранение аппаратных зависаний/A13 не входит в этап.

## Метрики

`Metrics()` возвращает thread-safe snapshot без labels с operation ID/key. Counters локальны процессу, долговечные попытки/rechecks/failures находятся в SQL. Экспорт в production telemetry остаётся частью последующего подключения.

| Поле | Значение |
|---|---|
| Journal.Pending/Aborted/PendingDue/CleanupDue | Размер очередей и backlog: expired pending (включая backoff) / due aborted |
| Journal.PendingLag/CleanupLag, Overdue | Максимальная задержка от expiry/cleanup_next_at; количество старше OverdueAfter |
| Attempts/Errors, Passes/PassErrors/Skipped | Попытки задач/их ошибки, отдельные исходы pass и отсутствие лидерства |
| Expired/Cleanups/LeadershipLosses | Наблюдённые подтверждённые aborted после recovery, успешные cleanup attempts, потеря pin |
| ReappearedObjects | Наблюдения существующего **final** blob при rechecks>0; не уникальные ключи. Temp всегда очищается, но не включён в этот счётчик |
| SQLCalls/IOCalls и накопленные latency | SQL-фазы (одна может включать несколько statements), storage cleanup attempts и длительности фаз/pass |
| Journal.Rows/Bytes, SampledAt | Число journal rows, фактический pg_total_relation_size с индексами/TOAST, свежесть snapshot |

Точные journal gauges требуют aggregate scan раз в успешный проход, ограниченный SQLTimeout; при ошибке сохраняется прежний snapshot с прежним SampledAt. Сумма latency параллельных фаз может превышать wall-clock pass time. При росте журнала нужно измерять стоимость gauge scan и следить за stale sampling; worker не удаляет tombstones ради метрик или capacity.

## Тесты

Тестовые schemas изолируют очереди и Local roots. PostgreSQL lock diagnostics, channels и test subprocess barriers синхронизируют фазы. Короткие сроки служат только тестам; expiry проверяется по DB clock.

- Реальный child process убивается после Put/partial temp либо committed, до возврата результата; новый worker отменяет expired pending и удаляет оба имени, сохраняя committed и bytes.
- Late writer публикует после нескольких missing rechecks; tombstone сохраняется, finalize запрещён, следующая проверка убирает объект. Restart продолжает сохранённое расписание.
- READ COMMITTED recovery начинает транзакцию до expiry, ждёт users lock и отменяет по свежему времени; живая T2 выигрывает гонку и сохраняет committed blob.
- Неизвестные результаты expiry, confirmation и bookkeeping проверяются отдельно. Executor shims скрывают результат реальной SQL-транзакции; это не wire-level тесты. Отдельный pgwire net.Conn shim подавляет настоящий COMMIT/ReadyForQuery и даёт pgx transport EOF во всех трёх точках.
- Delete failure, bookkeeping до COMMIT и после COMMIT, stale tickets, invariant reference включая trash; никаких SQL row locks во время I/O (`FOR UPDATE NOWAIT`).
- Несколько workers, local non-overlap, batch/concurrency/rate limits, уничтожение только coordinator backend; новый лидер завершает cleanup, в том числе пока старый I/O ещё жив.
- Устойчиво failing key и непишущий bookkeeping не блокируют хвост; отдельный pending error backoff сохраняется после restart. Unit tests проверяют интервалы/caps и validation policy.

Команды используют `GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off GOCACHE=/tmp/gocloudengine-audit-cache`, `-mod=readonly`; зависимости не меняются. Runtime tests с HTTP sockets и Docker запускаются вне sandbox после разрешения. Результаты итогового прогона и ограниченного benchmark приведены ниже.

## Результаты проверки

- `go test -mod=readonly ./...` — PASS.
- `go test -mod=readonly -race ./...` — PASS.
- `go vet -mod=readonly ./...` и `go vet -mod=readonly -tags=integration ./test/integration/...` — PASS.
- `git diff --check` — PASS; новые Go-файлы отформатированы gofmt.
- `go test -mod=readonly -race -count=1 -tags=integration ./test/integration/...` — PASS на реальной PostgreSQL 17, включая tests этапов 1–6. До разрешённого запуска вне sandbox Docker socket был недоступен; это не считается успешным прогоном.
- `go test -mod=readonly -tags=integration ./test/integration/... -run '^$' -bench '^BenchmarkUploadReconcilerBatch$' -benchtime=3x -count=1 -benchmem` — PASS.

Ограниченный benchmark на PostgreSQL 17/Local, AMD Ryzen 5 5500, batch=100, concurrency=4; rate budget намеренно выше измеренного throughput, чтобы измерять обработку. Значения — среднее трёх итераций. Rate cap отдельно проверяется runtime integration test.

| Journal rows | Время pass | Обработано/pass | SQL statements/pass (pgx tracer) | Storage calls/pass | Heap allocations/pass | Backlog/lag после pass |
|---|---|---|---|---|---|---|
| 100 | 237.9 ms | 100 | ~1612 | 200 | ~3.40 MB | 0 / 0 s |
| 1000 | 234.4 ms | 100 | ~1611 | 200 | ~3.41 MB | 900 / 1.226 s |

В измеренный цикл входит тестовое UPDATE, заново делающее все aborted due перед каждым pass. Для 100 rows после первого удаления проверяются missing; для 1000 rows cursor проходит другие ключи. Storage calls — Stat + DeleteUpload, а не число kernel syscalls. Накопленная SQL-фазовая latency составляла ~0.876/~0.761 s/pass из-за параллельной работы; wall-clock указан отдельно. Стабильные budget/allocations и остаток 900 показывают ограниченность pass, не доказательство обслуживания миллиона tombstones за сутки. Длительный saturation test, capacity/admission policy, PostgreSQL 16, failover/TLS, power-loss и общая HTTP/share rollout-приёмка здесь не выполнялись.

## Исправление P2: rate token после резервирования worker

Ожидание общего burst=1 limiter перенесено из dispatcher в свободный worker непосредственно перед process. Блокировка dispatcher на занятой worker capacity больше не расходует токен заранее. Все workers используют один limiter; ожидание занимает один из ограниченных worker slots.

Worker отправляет buffered acknowledgement после Wait и проверки context, до process. Dispatcher продвигает keyset cursor только после успешного acknowledgement. Отмена ожидания или невозможность вместить reservation в deadline оставляет не начатую задачу доступной следующему pass; обработанные неуспешные задачи продолжают продвигать cursor, сохраняя защиту от starvation. Buffered acknowledgement и ограниченный results channel позволяют завершить workers даже при отмене dispatcher. SQL T2/T3, правила подтверждения aborted и storage cleanup не изменены.

Изменения этой правки ограничены `internal/maintenance/upload_reconciler.go`, `test/integration/upload_reconciler_test.go` и этим отчётом. Регрессия с concurrency=1, rate=10/s и первой задачей 250ms воспроизводит старый dispatcher через Go overlay без отката рабочих файлов: интервал запуска задач 2/3 составил 3.5ms, тест ожидаемо упал. Проверка исправления допускает 20ms на scheduler/SQL jitter относительно интервала 100ms. Отдельный вариант concurrency=3 проверяет общий rate, параллельную работу и завершение всех задач. Дополнительные тесты проверяют отмену rate wait и ранний отказ Wait из-за deadline с повторной обработкой оставшихся due jobs тем же worker.

Сохранены тесты failing-key starvation, потери advisory lock и окончания старого I/O после смены лидера. Benchmark выше относится к исходному замеру этапа 6. Rate limiter ограничивает допуск задач; время фактического исполнения также зависит от планировщика Go/OS и задержек БД. Для нескольких workers после долгих runtime pauses гарантия жёсткого real-time интервала не заявляется.

После исправления P2 прошли `go test -mod=readonly ./...`, `go test -mod=readonly -race ./...`, оба vet checks, `git diff --check` и полный PostgreSQL 17 integration suite с `-race -count=1` (50.557s), включая новые rate/cancellation/deadline tests и прежние starvation/leadership tests. Использованы те же offline Go environment flags и разрешённый запуск Docker/HTTP sockets вне sandbox. Commit/push и подключение production worker не выполнялись.
