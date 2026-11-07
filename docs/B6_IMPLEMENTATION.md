# B6 — File Durability & Maintenance Scalability (A13 + A16)

Дата: 2026-11-07. До начала проверены B5 commit `23663f2` и чистое рабочее дерево.
B6 commit не создавался. Новых зависимостей нет.

## Подтверждённые проблемы актуального кода

- Local уже публиковал через **atomic create-if-absent hard link**, не rename.
  No-overwrite защита A02 сохраняется. Но directory fsync после публикации
  игнорировался, создание shard ancestors не завершалось подтверждённой sync
  цепочкой, chmod выполнялся после file sync.
- Delete возвращал успех без fsync удаления directory entry. После этого janitor
  мог удалить metadata, хотя сохранность удаления ещё не подтверждена.
- fsck держал все rows, object map, known map и все детали проблем в памяти.
  Ограничение CLI на печать 100 примеров не ограничивало память самого отчёта.
  Его старая object membership проверка не учитывала pending journal identities.
- Storage Walk использовал fs.WalkDir (полный ReadDir/sort каталога), а managed
  cleanup читал все attempts одной identity сразу.
- purgeFiles мог останавливаться на проблемном начальном batch. purgeFolders
  останавливался после неполного batch, даже если удалён один уровень цепочки.
- Partial live indexes не обслуживали deleted child/FK lookup. Кандидаты с одним
  deleted_at требовали сортировки всего совпадающего диапазона.
- Expiry index refresh уже добавлен B4. Однако volatile LEAST с clock_timestamp
  мешал использовать его как range bound; редкий cleanup сканировал всю таблицу.
- Целевая самопроверка воспроизвела redirect cleanup через symlink в managed
  staging directory к чужому shard. Добавлена проверка namespace до удаления.

Уже исправленные в A02/B3 механизмы **не переписывались**: CleanupTemp — no-op,
online destructive fsck запрещён, cleanup только после подтверждённого aborted,
unknown COMMIT разрешается новой primary transaction, journal tombstones и
повторные rechecks сохраняются, physical upload budget удерживается живым writer.

## A13: контракт успешного Local Put / PutUpload

При nil выполнены следующие операции:

1. Запись идёт в уникальный staging attempt, привязанный к operation ID + полному
   storage key. Его имя не переиспользуется.
2. Mode 0640 выставлен через открытый FD **до** fsync файла. Ошибки chmod, write,
   file sync и close возвращаются до публикации.
3. Target shard directories создаются через anchored os.Root.
4. Link публикует целый inode **только при отсутствии target**; замены существующего
   объекта и check-then-rename fallback нет.
5. Fsync завершается для target shard, его parent shard и objects root, снизу
   вверх. Это покрывает entries новых directories и конкурентное создание того
   же shard другой загрузкой. Максимум три blob-directory sync, не обход дерева.
6. Собственное staging имя удалено, его directory/nearest existing ancestor
   синхронизирован. Empty managed key/operation directories удаляются с sync их
   родителей. Неизвестные staging имена не затрагиваются.

NewLocal при writer initialization синхронизирует созданную/существующую ancestor
цепочку один раз, до filesystem mount/root boundary. Учитывается разрешённый
путь configured root. Ошибка этой инициализации запрещает startup. Для fsck есть
отдельный **OpenLocalReadOnly**: без mkdir/fsync/health-write, существующее дерево
может не иметь .tmp. Write methods такого handle возвращают ErrReadOnly, включая
запрет deferred staging cleanup после отклонённого PutUpload.

При ошибке directory fsync **после Link** возвращается ErrPublicationUncertain:
final key может существовать. Put удаляет только своё staging имя, никогда final
как компенсацию. Ошибка не разрешает повторную запись поверх key или удаление
по предположению отсутствия COMMIT. Pipeline A02 не выдаёт успешную новую
финализацию на основании ошибочного Put; Cancel/Resolve использует прежний journal
протокол. Если outcome уже committed, upload cleanup к blob не допускается.

Delete подтверждает directory sync после unlink; retry missing key также sync-ит
nearest existing ancestor. Metadata retention row удаляется только после nil от
Delete. Если fsync failed, trash row остаётся и retry безопасен. Пустые blob shard
каталоги сохраняются: максимум 256 + 65536 для canonical keys. Это устраняет race
удаления parent directory с конкурентным publish; staging dirs всё ещё убираются.

### Файловая система и предел гарантии

Контракт означает корректную последовательность и подтверждение fsync со стороны
ОС. Он предполагает persistent Linux filesystem, исправный kernel/драйвер/устройство,
которые честно исполняют cache flush/FUA, доверенный эксклюзивно управляемый storage
namespace и durable mount/provisioning. Fsync файла сам по себе не обеспечивает
сохранность его directory entry: [Linux fsync(2)](https://man7.org/linux/man-pages/man2/fsync.2.html).

Для ext4 deployment следует сохранять штатный journaling/data=ordered и write
barriers; не выводить durability из одного rename или интервала journal commit.
Параметры и ограничения описаны в [ext4 kernel documentation](https://docs.kernel.org/admin-guide/ext4.html).
Для XFS требуется исправный journaling stack и те же работающие flush guarantees;
отдельная проверка конкретной конфигурации остаётся необходимой:
[XFS documentation](https://docs.kernel.org/admin-guide/xfs.html).
Volatile device/controller cache без корректного flush либо защищённого питания
не даёт требуемого подтверждения:
[Linux writeback cache control](https://docs.kernel.org/block/writeback_cache_control.html).

Tmpfs, ephemeral container layers, NFS/FUSE и иные конфигурации не получают
универсальной power-loss гарантии от этих изменений. На других ОС directory sync
может вернуть unsupported: writer initialization/Put завершается ошибкой, а не
обещает неподтверждённую durability. Linux capacity policy B3 не менялась.

I/O error может означать более широкую неисправность volume. Он возвращается
клиенту/диагностике, а неопределённый published объект сохраняется до authoritative
resolution. Понадобятся проверка устройства, read-only hash audit и при необходимости
paired restore. Успех syscall не доказывает отсутствие bit rot или честность
hardware. **Настоящий power-loss стенд не запускался.** Process crash tests и fault
hooks проверяют control flow/visibility, а не сохранность после обесточивания.

## Безопасный cleanup и сохранённые инварианты

- Expiry reservation/upload deadline запрещает новую финализацию, но не доказывает
  остановку writer и не освобождает physical budget по таймеру.
- Только confirmed aborted + отсутствие files references позволяет DeleteUpload.
  При ошибке/недоступности primary destructive cleanup не выполняется.
- pending/committed/aborted, immutable identity, users → operation lock order,
  unknown COMMIT resolution и бессрочные tombstones остались A02/B3.
- Поздний writer после abort может снова оставить объект; тот же tombstone
  обнаруживает его очередным bounded recheck. Missing pass не забывает identity.
- DeleteUpload читает attempts по 128, сохраняет неизвестные имена и возвращает
  ограниченную выборку ошибок. Cleanup идемпотентен, другой key не удаляется.
- До destructive I/O все компоненты managed directory проверяются через Lstat:
  symlink/non-directory приводит к fail closed. Это защищает malformed/restored
  namespace; против hostile concurrent local filesystem mutation гарантия не
  заявляется — root может изменять только доверенное приложение/оператор offline.
- Active staging с искусственно старым mtime сохраняется; возрастная уборка всё
  ещё no-op. Legacy/untracked blobs — только report, без автоматического GC.
- Подтверждённые committed uploads не удаляются upload reconciler. Прежний
  пользовательский soft-delete + retention purge остаётся отдельным разрешённым
  сценарием: durable unlink предшествует metadata deletion.

## A16: bounded read-only fsck

FsckStore больше не предоставляет AllFiles. Используются:

- фиксированный UUID high watermark metadata scan;
- keyset pages по primary key id, default batch 256, максимум 1000;
- fresh CurrentFile для перепроверки missing/corrupt после FS наблюдения;
- batch reference probes по storage_key в files **и upload_operations**;
- повторный reference probe после Stat кандидата, до отчёта об untracked object.

Начальный запрос требует primary PostgreSQL. CLI не держит долгую snapshot
transaction. T1 уже durable до публикации; поэтому pending/unknown T2 blob имеет
journal reference и не объявляется orphan по устаревшей files выборке. Состояние
aborted/committed journal также считается managed. DB error останавливает этап,
а не превращается в отсутствие reference.

Память отчёта ограничена: default 100, максимум 1000 примеров **на каждый** тип
missing/corrupt/untracked; отдельно ограничены error details. Полные counters,
Problems(), ReadErrors, OrphanBytes и HashedFiles сохраняют смысл для всего прохода,
а не только samples. SHA-256 читается потоково с одним 32 KiB buffer. Overflow byte
counter насыщается с признаком ByteCountOverflow. Storage Walk читает по 128 entries,
без сортировки всего shard, игнорирует .tmp/symlinks, имеет depth cap 64.

Рабочая память — O(metadata batch + reference batch + samples + directory depth ×
128), не O(все rows/objects). Время полного прохода остаётся линейным по metadata,
объектам и проверенным bytes; также остаются DB round trips, особенно при массовых
ошибках, требующих fresh per-file confirmation.

CLI:

```sh
go run ./cmd/app fsck --batch=256 --samples=100 --timeout=30m --grace=1h
# Ускоренный аудит existence/size; НЕ подтверждает SHA-256:
go run ./cmd/app fsck --metadata-only --batch=1000 --samples=20
```

По умолчанию hash checking включён. --delete-orphans отвергается до config/IO.
SIGINT/SIGTERM/deadline возвращают partial bounded report; progress счётчики идут
в stderr после batch. Context проверяется между DB, объектами и read chunks.
Нельзя обещать прерывание уже зависшего kernel FS syscall.

Это live audit, не атомарный snapshot PostgreSQL+storage. Insert ниже cursor может
не попасть в проход, выше captured high watermark — не входит; изменения внутри
диапазона могут попасть. Удалённые/изменённые строки перепроверяются и учитываются
как Changed. Untracked — кандидат на момент fresh observation, **не доказательство
права удалить**. Для окончательной сверки нужны остановленные writers/maintenance
или согласованный snapshot/paired backup B2. Destructive offline GC B6 не вводит.

## A16: bounded janitor и прогресс

Каждый RunOnce имеет deadline 10 минут; query/victim budgets — 5 секунд для
candidate/owner/file/folder этапов. Default batch 100; максимум 1000 file victims
и 1000 folder victims за проход. Shares/refresh cleanup ограничены 1000 rows на
SQL вызов. Context не может мгновенно остановить зависший filesystem syscall.

Files выбираются hints через keyset (deleted_at,id) без прежнего batch row lock.
Каждый victim заново проверяется под **users → file** lock. NOWAIT owner lock
позволяет пропустить занятого владельца, не меняя общий lock order. I/O выполняется
под этим разрешением, durable Delete — до DeleteFile/COMMIT. Ошибка не мешает
следующим victims, их metadata сохраняются; подробности ошибок ограничены.

Cursor и fixed cutoff полного sweep сохраняются между passes в процессе.
Постоянно ошибочный начальный prefix больше не удерживает очередь; retry происходит
после обхода текущего диапазона. Restart повторит часть idempotent работы. Это
не distributed lease/backoff store; несколько janitors координируются PostgreSQL
owner locks. При перегрузке фиксированный срок повтора/освобождения места не обещается.

Folders обходятся до нулевого прогресса либо budget, независимо от неполного batch.
После удаления leaves cursor может начать новый round для открывшихся родителей.
Все attempts ограничены budget, бесконечного RunOnce нет. Folder удаляется только
при отсутствии children **и любых file references**; failed file удерживает свою
ветку вместо прежнего ON DELETE SET NULL для ещё не убранных files. Остальные ветки
продолжают обрабатываться. Исторический folder_id upload journal не переписывается.

Диагностика: прежние attempt/success/errors плюс file/folder attempts, victim failures,
budget exhaustion и retention backlog lag по oldest deleted row через indexes.
Счётчик budget означает достижение лимита, не точный remaining count. При большом
backlog нужно сопоставить JANITOR_INTERVAL, производительность storage и arrival
rate: bounded pass не означает, что произвольная нагрузка будет обслужена без lag.

## SQL и migration 000012

Измерения подтвердили необходимость:

- folders_parent_all_idx(parent_id): включая deleted, для child lookup/FK;
- files_folder_all_idx(folder_id): включая deleted, для FK и no-file predicate;
- folders_deleted_idx(deleted_at,id) WHERE deleted_at IS NOT NULL;
- files_deleted_idx расширен с (deleted_at) до (deleted_at,id), прежнее имя/prefix
  сохранены; большой timestamp tie больше не требует full sort.

Это три новых индекса и один расширенный, не произвольный набор оптимизаций.
INSERT/parent move обновляют дополнительные full FK indexes; trash transition
добавляет folder deletion entry и более широкий file deletion entry. Их размер
и write/WAL amplification нужно учитывать на production dataset.

Quota SUM не заменялся counter: full owner-quota index 000007 уже существует;
на fixture одного владельца planner корректно выбрал Seq Scan всей его доли.
Upload recovery/cleanup использует прежние expression/partial indexes A02.
Refresh expiry index B4 сохранён: новый predicate `expiry < caller_cutoff AND
expiry < clock_timestamp()` эквивалентен прежнему LEAST, но первое сравнение
sargable. DB-clock guard не допускает ранней утраты used hashes. Бounded удаление
через PK array не сканирует весь target повторно ради join.

Migration 12 — offline, в существующих advisory-lock/SQL budgets B1. Up/down/up
проверен на 10000 существующих folders и 20000 files без изменения строк. Down
восстанавливает прежние indexes, данные/journal/session fields не меняет. Production
CLI rollback по-прежнему запрещён при непустом upload journal; обхода guard нет.
На очень больших таблицах index build может превысить существующий 30s SQL budget:
это требует staging measurement и согласованного maintenance плана, не скрытого
снятия timeout. Ошибка/dirty schema запрещает запуск нового writer.

Порядок deployment: paired backup → остановка writers/workers → migration 12 →
штатный B2 grants step → B6 app/readiness → ingress. Все writers должны соблюдать
новый durability contract; mixed old/new writers не дают заявленной гарантии.
Readiness и backup schema guard обновлены с 11 до **12**, backup format не менялся.
Restore drill включает files, journal, blob и SHA-256; B4 security и B5 pagination
не переписывались. Backup verifier остаётся отдельным offline B2 инструментом:
его Python maps не стали bounded от изменений fsck.

## SQL EXPLAIN и benchmark

Полные EXPLAIN (ANALYZE,BUFFERS,FORMAT JSON), данные всех трёх повторов и fixture
описание сохранены в [B6_SQL_PLANS.json](B6_SQL_PLANS.json). Изолированная PostgreSQL
17: 20000 folders, 30000 files, 20000 refresh rows (100 истёкших family deadlines),
20000 journal rows. Writes выполнялись с rollback. Это warm-cache single-session
замеры, не production latency/SLA и не fsync COMMIT benchmark.

Для indexes один и тот же актуальный candidate SQL сравнивался на schema 11/12.
Для refresh сравнение original B4 DELETE с B6 bounded/indexable DELETE на тех же
100 истёкших строках. Таблица ниже — медианы трёх выполнений, ms.

| Операция | До, ms | После, ms |
|---|---:|---:|
| Quota SUM | 3.878 | 3.810 |
| Deleted children lookup | 0.775 | 0.048 |
| File FK lookup | 1.540 | 0.045 |
| File candidates, 100 | 7.120 | 0.152 |
| Folder candidates, 100 | 19.880 | 0.269 |
| Folder DELETE + FK triggers | 2.572 | 0.303 |
| Refresh cleanup, 100 expired | 1.999 | 0.322 |
| Upload due candidates | 0.094 | 0.091 |
| Aborted cleanup candidates | 0.094 | 0.098 |
| INSERT 1000 folders | 38.670 | 39.629 |
| INSERT 1000 files | 48.501 | 46.637 |
| UPDATE trash 1000 files | 18.855 | 19.906 |

В планах Seq Scan deleted children/FK сменился Bitmap/Index scan; candidate full
sort исчез. Expiry cleanup использует существующий family expiry index и PK.
Write measurements показывают небольшую цену дополнительных indexes и шум cache:
например, folder insert +~2.5%, trash update +~5.6%; file insert в этом прогоне
не замедлился. Эти проценты не следует переносить на реальную WAL/disk нагрузку.

Воспроизведение:

```sh
B6_SQL_BASELINE=1 B6_SQL_PROFILE_DIR=/tmp/gce-b6-sql-before \
 go test -mod=readonly -tags=integration ./test/integration -run '^TestB6SQLProfile$' -count=3 -v
B6_SQL_PROFILE_DIR=/tmp/gce-b6-sql-after \
 go test -mod=readonly -tags=integration ./test/integration -run '^TestB6SQLProfile$' -count=3 -v
```

Baseline flag откатывает только migration 12 в disposable schema до seed. Обе
версии SQL содержатся в harness; production данные не используются.

## Память fsck и время

`go test -mod=readonly ./internal/maintenance -run '^$' -bench '^BenchmarkFsckLarge$'
-benchtime=1x -benchmem -count=1`. Synthetic generated metadata, все blobs missing,
без реального DB/IO. До — исходный Inspector B5, после — bounded Inspector B6.
Peak дополнительного HeapAlloc sampled через runtime.MemStats с вычетом baseline
после GC; это наблюдение, не точная RSS и не математический верхний предел GC.

| Metadata rows | До: peak heap / время | После: peak heap / время |
|---:|---:|---:|
| 10000 | 3.58 MiB / 3.10 ms | 2.90 MiB / 3.96 ms |
| 100000 | 29.33 MiB / 28.89 ms | 3.36 MiB / 40.24 ms |
| 500000 | 167.61 MiB / 169.00 ms | 3.40 MiB / 204.73 ms |

На 500000 rows peak меньше примерно в 49 раз; время здесь выросло ~21% из-за
fresh per-problem confirmation, а total allocation остаётся O(N). Bounded
retention подтверждается отдельно batch/sample tests, включая 200000 generated
rows, 30000 настоящих PostgreSQL rows и большие single-shard directories.
Для healthy data стоимость SHA-256/IO определяется общим объёмом bytes; постоянное
время полного аудита не обещается. Deep chain 1100 folders убирается за два
bounded pass (1000 + 100), не за 1100 janitor intervals.

## Проверки и ограничения

Среда: Arch Linux, Go 1.27.3, Docker 29.9.3, Compose 5.7.0. Общие unit tests
использовали tmpfs; filesystem fault/race дополнительно запускался с TMPDIR в
отдельном временном каталоге на ext4, который удалён после тестов.
Docker — только отдельные Testcontainers / случайные Compose projects, временные
volumes и тестовые secrets. data/, реальные volumes и пользовательские secrets
не изменялись.

| Проверка | Результат |
|---|---|
| go test -mod=readonly ./... | PASS |
| go test -mod=readonly -race ./... | PASS |
| go vet -mod=readonly ./... | PASS |
| Полный PostgreSQL integration suite (PG17), включая migration lifecycle и restore | PASS |
| Target SQL race (PG16): B6, reconciler, unknown COMMIT, B3 live writer, B4 retention | PASS |
| File sync/shard creation/three directory sync fault injections | PASS |
| Restart visibility, no overwrite, old active staging, late writer/aborted rechecks | PASS |
| Cleanup DB outage / in-flight T2 / committed preservation / namespace symlink | PASS |
| fsck samples/pages/cancellation/large metadata; janitor failed prefix/deep chain/budget | PASS |
| Storage -race на ext4, отдельный temporary TMPDIR | PASS |
| Read-only storage open и write-method rejection без namespace mutations | PASS |
| EXPLAIN before/after, three runs, large populated up/down/up | PASS |
| Docker image build | PASS |
| Production TLS/readiness/grants/XFF + paired restore SHA-256 smoke | PASS |
| Dev Compose smoke | PASS |
| Python B2 backup/Compose contracts (11) | PASS |
| git diff --check | PASS |
| Настоящий power-loss/block-device fault injection | SKIP: отдельного стенда обесточивания/VM power cut нет; hooks/process exit это не заменяют |
| Отдельный XFS и non-Linux durability стенд | SKIP: функциональные FS tests выполнены на tmpfs/ext4, не на этих конфигурациях |

Одна целевая итоговая самопроверка выполнена, подтверждённый namespace redirect
исправлен регрессионным тестом. Planned EXPLAIN дополнительно подтвердил volatile
expiry predicate; исправление не меняет семейство/retention policy B4. Общего
повторного security review и посторонних A14/A18/A20 изменений не проводилось.

Остаются зависимости от fsync/hardware, доверенного storage namespace и исправной
primary DB; online scan не snapshot; budget ограничивает throughput, а FS syscall
может задержать cancellation/shutdown. Большие index builds требуют подготовки
в рамках B1 budgets. Unknown/legacy objects и journal tombstones не удаляются
автоматически. Отдельного power-loss доказательства нет.

Итог: **B6 IMPLEMENTED**. Проверки завершены; SKIP явно указан и не считается PASS.

## Изменённые файлы

- `README.md`
- `cmd/app/fsck.go`
- `cmd/app/fsck_test.go`
- `cmd/app/serve.go`
- `docs/B6_IMPLEMENTATION.md`
- `docs/B6_SQL_PLANS.json`
- `internal/auth/store.go`
- `internal/database/migrations/000012_maintenance_indexes.down.sql`
- `internal/database/migrations/000012_maintenance_indexes.up.sql`
- `internal/maintenance/b6_benchmark_test.go`
- `internal/maintenance/b6_scalability_test.go`
- `internal/maintenance/fsck.go`
- `internal/maintenance/fsck_store.go`
- `internal/maintenance/fsck_test.go`
- `internal/maintenance/janitor.go`
- `internal/maintenance/janitor_test.go`
- `internal/maintenance/store.go`
- `internal/storage/durability.go`
- `internal/storage/durability_linux.go`
- `internal/storage/durability_other.go`
- `internal/storage/durability_test.go`
- `internal/storage/local.go`
- `internal/storage/storage.go`
- `internal/storage/walk.go`
- `internal/upload/readiness.go`
- `scripts/backup.py`
- `test/integration/b4_security_test.go`
- `test/integration/b6_maintenance_test.go`
- `test/integration/b6_sql_profile_test.go`
- `test/integration/migrate_lifecycle_test.go`
- `test/integration/upload_operations_test.go`
- `test/integration/upload_restore_test.go`
