# B3 — A04: Resource Exhaustion Protection

Основание: A04 в `IMPROVEMENT_PLAN.md`, инварианты и раздел взаимодействия с A04
в `A02_DESIGN.md`. Базовый commit B2: `05796ca`. Публичный multipart API,
идентификаторы операций, owner isolation, T1/T2/T3 и cleanup-протокол сохранены.
Новых зависимостей нет. Resource budgets не дают полномочий на удаление bytes.

## Уровни гарантий

| Бюджет | Механизм и область |
|---|---|
| Квота bytes владельца | PostgreSQL, owner row lock, durable pending reservations; общий для экземпляров с общим primary и новым protocol path |
| Число files + pending file slots | PostgreSQL, тот же owner lock; включая trash и нулевые файлы |
| Число folders/shares | PostgreSQL, count и INSERT в одной READ COMMITTED transaction под owner lock |
| Одновременные uploads / uploads одного пользователя | Один общий `UploadBudget` на процесс, до multipart parsing/T1/Put |
| Активный staging | Процесс: сумма полных `MAX_UPLOAD_BYTES` charges принятых writers не выше staging budget |
| Disk/inode headroom | Linux statfs до admission и во время streaming; отказ при нехватке, не атомарная filesystem reservation |
| Argon2 verification | Процесс: bounded running slots и суммарное число admitted calls `slots + queue` |

Upload parallelism, staging и Argon2 **не являются distributed budgets**. Два
процесса имеют два набора slots; перезапуск не восстанавливает их счётчики.
Quota/count гарантии PostgreSQL требуют, чтобы все writers использовали этот
путь и согласованные count limits. Прямой административный SQL, старые binaries
и низкоуровневый `UploadOperationTx.Create` для fixtures не входят в контракт
admission. Низкоуровневые constructors оставлены для A02 tests; production wiring
обязательно устанавливает file/folder/share limits и общий process budget.

## T1, reservations и неизвестный размер

Migration 10 добавляет nullable `upload_operations.reserved_bytes`, constraint
нулевой/NULL reservation для terminal states и owner/pending covering index.
Существующая pending операция получает консервативную reservation, равную всей
quota owner; суммарная charge может оказаться выше quota. Это закрывает новые
admissions до A02 resolution, не изменяет исход операции и не удаляет объект.
Суммы считаются PostgreSQL numeric и saturate до bigint до передачи в Go.

Нормальный writer сообщает T1 серверный `MAX_UPLOAD_BYTES`, **не Content-Length**.
Под owner lock T1 считает все stored file bytes, включая trash, и reservations
всех pending, включая истёкшие. Charge = min(server max, quota − used − reserved).
Отрицательный остаток или уже полностью занятый другими pending budget дают
`413 quota_exceeded`. Когда quota исчерпана существующими files и других pending
нет, допускается reservation 0 для zero-byte upload, если есть count slot.
Параллельные zero-byte операции при нулевом остатке допускаются консервативно
по одной. Это совместимо с прежним API, но может отклонить маленький upload,
пока другой writer держит большой pessimistic reserve. Safe expansion и доверие
к заявленному размеру не добавлялись.

Confirmation после успешного COMMIT возвращает собственный reserve как верхнюю
границу чтения. Receiver ограничивает поток существующим boundedReader: excess
не превращается в ложный EOF и не публикуется. T2 повторяет quota/count/expiry и
size <= own reservation, атомарно INSERT files + committed + reserved_bytes=0.
Переход не расходует quota дважды. SQL rollback откатывает и metadata, и release.
T3/expiry resolution меняет pending → aborted и logical reservation → 0 одним
COMMIT. Неизвестный COMMIT по-прежнему разрешается новой primary transaction с
тем же owner/operation lock; неизвестный исход сам по себе ничего не освобождает.
После crash reservation остаётся durable до подтверждённого terminal transition.

NULL сохраняется только для низкоуровневых legacy/test fixtures, которые не
выполняют quota admission; новый HTTP/in-process Pipeline всегда запрашивает
положительный серверный maximum, даже для фактически пустого файла.

## Физические budgets и lifecycle

Upload slot берётся до чтения multipart и создания journal row. Он удерживается
до реального возврата writer/finalizer/resolver, а не до отмены request или SQL
expiry. Зависший/поздний Put может продолжать занимать slot после aborted.
Именно поэтому logical release в T3 не является release physical budget.
При раннем отказе HTTP/1 ставятся Connection: close и read deadline: net/http не
может бесконечно дочитывать тело медленного клиента после resource error.

До admission statfs available bytes должны покрывать disk floor + все текущие
полные charges + новый maximum; inode check оставляет floor + 8 inodes на writer
(staging path/file и shards). Это консервативно, уже записанные bytes могут
учитываться дважды. Probe повторяется на чтении streaming chunks, с 64 KiB
запасом перед очередной записью. Linux использует Bavail/Ffree; zero total inodes
означает, что FS не сообщает inode statistics. Неизвестное число
inodes не трактуется как бесконечное измеренное значение. Ошибка capacity probe
закрывает upload admission. На non-Linux backend probe возвращает unsupported:
uploads fail closed, общей portable statfs-гарантии нет.

Headroom — наблюдение, не OS quota: другие процессы, несколько replicas,
readiness probes, metadata allocation и внешние writers могут изменить свободное
место между проверкой и записью. Staging budget ограничивает активные payload
charges, не весь размер FS и не journal/retained orphans. После окончания writer
charge/slot освобождается, но оставшийся published/staged мусор продолжает
занимать реальный диск и учитывается statfs. После crash процессные charges
исчезают, реальные bytes — нет. Только существующий A02 confirmed-aborted worker
может их чистить; pending/unknown/committed не становятся кандидатами по возрасту.

## Count quotas

Все counts — на владельца. File count включает trash и pending file slots;
folder count включает soft-deleted rows; share count включает expired links и
ссылки на trash, пока rows существуют. Hard purge/revocation возвращают slots;
soft delete сам по себе не позволяет бесконечно создавать metadata. Folder и
share INSERT защищены owner lock, в том числе при прямом вызове configured
PostgresRepository на pool; сервис сохраняет существующие owner/tree проверки.

Переименование/перемещение не создают rows и не требуют нового slot. Trash restore
API сейчас отсутствует; восстановление существующей строки не добавляет count.
Backup restore сохраняет rows/journal целиком и может вернуть dataset выше новых
лимитов. Существующие данные сверх лимита не удаляются: чтение, rename, move,
delete/revoke сохраняются, новые admissions/creates отклоняются до снижения count.
Существующий предел listing 1000 детей папки не менялся (A11 вне B3).

## Argon2id

Login, dummy verification неизвестного email и подтверждение пароля при TOTP setup
используют один pool процесса. Dummy hash initialization также выполняется внутри
slot. При занятых `slots + queue` новый вызов получает одинаковый
`503 resource_argon_queue` независимо от существования email. Context проверяется
до admission, при ожидании slot и ещё раз перед тяжёлой работой. Отменённый waiter
не запускает Argon2 и освобождает queue admission. Уже запущенный Argon2 не
прерывается context: slot удерживается до настоящего завершения функции.

Существующие PHC bounds сохранены: максимум 256 MiB Argon2 memory на verification,
обычный hash использует 64 MiB. Worst-case KDF memory <= slots × 256 MiB плюс
накладные расходы Go/requests. Default 1 slot выбран для B2 app RAM 768 MiB.
Это bound работающих KDF, не hard RSS: GC/allocator могут удерживать уже
неиспользуемую память. Container memory limit остаётся отдельной защитой.
Увеличение slots требует согласовать container RAM. Queue ограничивает число
ожидающих verification calls, не весь HTTP/server/DB ingress. JSON body limit и
10-секундный auth handler deadline сохранены. Trusted CLI `HashPassword` для
provisioning не является публичным password-verification endpoint.

## Конфигурация

| Переменная | Default |
|---|---:|
| `UPLOAD_MAX_CONCURRENT` | 8 |
| `UPLOAD_MAX_CONCURRENT_PER_USER` | 2 |
| `UPLOAD_STAGING_MAX_BYTES` | 8589934592 (8 GiB) |
| `STORAGE_MIN_FREE_BYTES` | 1073741824 (1 GiB) |
| `STORAGE_MIN_FREE_INODES` | 1024 |
| `MAX_FILES_PER_USER` | 100000 |
| `MAX_FOLDERS_PER_USER` | 10000 |
| `MAX_SHARES_PER_USER` | 10000 |
| `ARGON2_MAX_CONCURRENT` | 1 |
| `ARGON2_QUEUE_SIZE` | 8 |

Validate проверяет positive counts, per-user <= global, staging >= max upload,
отрицательные/непредставимые integers и переполнение суммы disk floor/reservations.
Upload slots ограничены 10000, Argon slots 16, queue 1024; queue=0 означает отсутствие
ожидания. Floors=0 выключают дополнительный операторский запас, но не разрешают
запись без измерения доступности. Параметры доступны через `.env` для dev и явный
environment whitelist production Compose. Resource отказы — безопасный 503 с
фиксированным `resource_<reason>`; прежние quota/size коды 413 сохранены.

Diagnostics: `gce_resource_rejected_<reason>_total`, uploads active, staging reserved
bytes, Argon active/waiting и cached `gce_resource_quota_reserved_bytes` из journal
sample. Fixed reasons: global/user upload, staging, disk, inodes, files, folders,
shares, Argon queue и quota admission. Нет user/IP/password/token labels или logs.

## Rollout и B1/B2 compatibility

Остановить все старые writers/workers/CLI, сделать paired backup B2, применить
migration 10, повторить B2 grants step, запустить только B3 binaries. Схема 9
не активирует B3: readiness требует clean schema 10 на primary. Старые binaries
не умеют учитывать reservations; mixed-version writers не поддерживаются.
Не очищать pending ради запуска нового сервиса, не уменьшать journal retention.
Production CLI rollback всё ещё запрещён при непустом upload journal.

Необходимые B2 изменения ограничены новыми environment параметрами, schema 10
readiness и backup schema guard; full journal CSV автоматически сохраняет новое
поле. B1 deadlines и migrations runtime не переписывались. Dev Compose unchanged.
Для старых schema 9 backup сначала использовать согласованную B2 recovery версию,
затем выполнить обычный offline upgrade до 10. Backup восстановление не является
обходом count limits или подтверждением, что старые writers остановлены.

## Проверки

Новые SQL tests `test/integration/b3_resources_test.go` используют настоящий
PostgreSQL и barrier: удерживается owner lock, все contenders видны в
`pg_stat_activity` как Lock waiters отдельного application_name, затем lock
освобождается. Sleep не используется как доказательство порядка. Покрыты:
concurrent reservations, rollback/atomic conversion, zero-byte count, concurrent
folders/shares, cancellation до/после T1, T1/T2 COMMIT errors, настоящий dropped
COMMIT wire response, expiry живого writer/late blob/aborted cleanup, ранние
global/per-user/staging/disk/inode отказы до journal/storage.

Unit tests проверяют bounded queues/cancellation/noninterruptible active work,
постоянство resource slots после отмены, disk/inode fail-closed, config overflow,
одинаковый отказ auth для known/unknown email, ранний отказ медленному HTTP/1.
Полный A02 suite продолжает проверять реальные crash/restart и wire faults.

Count/SUM queries работают с retained metadata; для очень больших существующих
datasets требуется измерение query plans/latency. B3 не реализует универсальную
глобальную очередь HTTP/SQL, byte/count quotas для всех пользователей вместе,
distributed staging reservations, storage fencing или journal GC.

Фактические результаты (Arch Linux, Go 1.27.3, Docker 29.9.3, Compose 5.7.0):

| Проверка | Результат |
|---|---|
| `go test -mod=readonly ./...` | PASS |
| `go test -mod=readonly -race ./...` | PASS |
| `go vet -mod=readonly ./...` | PASS |
| `go vet -mod=readonly -tags=integration ./...` | PASS |
| PostgreSQL 16: полный `go test -mod=readonly -tags=integration ./test/integration/... ./cmd/app -count=1 -timeout=8m` | PASS: integration 79.238s, cmd/app 3.095s |
| PostgreSQL 16: B3 tests с `-race`, включая отдельный parallel payload test | PASS |
| PostgreSQL 17: B3, paired restore и legacy migration tests с `-race` | PASS, 7.329s |
| Docker build final app image | PASS |
| B2 production smoke на B3 image: TLS/XFF/runtime grants/readiness/paired backup+restore/SHA-256 | PASS |
| Dev Compose smoke: gate, migration, upload/download/share, telemetry, shutdown, rollback guard | PASS |
| Python B2 backup/Compose regression tests (11) | PASS |
| `git diff --check` | PASS |

Один из повторных full PG16 запусков не дошёл до test suite: initdb временного
контейнера завершился с `invalid input syntax for type oid: "261w"` и panic.
Причина этого инфраструктурного сбоя не установлена. Следующий изолированный
full запуск прошёл; первый failure не выдаётся за успешную проверку. Docker и
сеть доступны, обязательных SKIP нет. Non-Linux/power-loss/distributed fencing
проверки не выполнялись и в гарантии B3 не включены.

Выполнена одна целевая самопроверка. Устранены отрицательный наблюдаемый queue
gauge при завершении work и неверное признание inode exhaustion у FS с zero
reported total. Vet также подтвердил отсутствие копирования atomic state при
настройке pipeline. Rejected slow HTTP/1 regression проверяет ранний resource
отказ без зависания на drain body. Полного повторного архитектурного review нет.

Для тестов использовались только новые Testcontainers, отдельные случайные
Compose projects, временные storage/secrets и test volumes. `data/`, существующие
volumes и пользовательские секреты не использовались. Git commit не создавался.

Итог: **B3 IMPLEMENTED**. Ограничения уровня процесса, statfs, GC/RSS, count query
scaling, длительных pending после crash и отсутствия distributed physical fencing
остаются явно описанными выше.

## Изменённые файлы

- `.env.example`
- `cmd/app/serve.go`
- `docker-compose.prod.yml`
- `docs/B3_IMPLEMENTATION.md`
- `internal/auth/resource_test.go`
- `internal/auth/service.go`
- `internal/config/config.go`
- `internal/config/resource_test.go`
- `internal/database/migrations/000010_resource_reservations.down.sql`
- `internal/database/migrations/000010_resource_reservations.up.sql`
- `internal/files/repository.go`
- `internal/files/upload_admission.go`
- `internal/files/upload_operations.go`
- `internal/files/upload_reconciliation.go`
- `internal/resource/limits.go`
- `internal/resource/limits_test.go`
- `internal/resource/pool.go`
- `internal/shares/repository.go`
- `internal/storage/capacity_linux.go`
- `internal/storage/capacity_other.go`
- `internal/upload/pipeline.go`
- `internal/upload/readiness.go`
- `internal/upload/receiver.go`
- `internal/upload/resources_test.go`
- `scripts/backup.py`
- `test/integration/b3_resources_test.go`
- `test/integration/migrate_lifecycle_test.go`
- `test/integration/upload_operations_test.go`
- `test/integration/upload_restore_test.go`
