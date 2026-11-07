# B5 — Folder Pagination, Rate Limiter, Configuration Contracts

Пакет: A11 + A12 + A19. Дата: 2026-11-07.
Перед началом проверены B4 commit `f80abb7` и чистое рабочее дерево. B3:
`95da8c5`. Git commit в рамках B5 не создавался.

## Актуальность требований

| Пункт | Состояние перед B5 | Решение |
|---|---|---|
| A11 listing после 1000 детей | Актуален: service возвращал 409 после выборки 1001 строки | Keyset pagination и UI continuation |
| A12 полный visitors map | Актуален: capacity обходила проверку интервала sweep | Независимый cadence и bounded admission |
| A19 period/digits TOTP | Актуален: параметры сохранялись, вычисление оставалось 30s/6 digits | Удалить неработающие настройки внутреннего API |
| A19 верхняя граница размера | Арифметические overflow-защиты уже были в B1–B3; отсутствовал разумный operator cap | 1 byte..1 TiB, сохранить прежние защиты |
| A19 PublicURL | Dev принимал относительные/неподходящие URI; production проверял только часть контракта | Общая строгая HTTP(S) base URL validation |
| A19 TTL | Family max 365 дней уже ограничен B4; access/refresh имели только положительный минимум | Документированные границы access/refresh; исключить subsecond TTL |
| A19 README | Пример stdin всё ещё содержал literal password | Скрытый интерактивный ввод через shell builtin |

## A11: API, ключ страницы и PostgreSQL

`GET /api/v1/folders` сохраняет `parent_id` и поле ответа `items`. Добавлены:

- `limit`: 1..1000, по умолчанию **1000** для совместимости прежних клиентов;
- `cursor`: opaque Base64URL JSON continuation;
- `next_cursor`: string либо `null` на последней странице;
- `has_more`: bool, согласован с наличием next cursor.

```json
{"items": [{"id": "...", "parent_id": null, "name": "Documents", "created_at": "..."}],
 "next_cursor": "opaque-value", "has_more": true}
```

Новая страница получается с теми же owner/parent, нужным limit и возвращённым
cursor. `limit=0`, отрицательное, более 1000, непарсящееся и переполняющее int
значение дают HTTP 400. Без limit/cursor каждый ранее успешный listing (<=1000)
возвращает те же папки. Старый клиент, игнорирующий новые поля, получает первую
страницу и для больших наборов; для полного обхода он должен поддержать cursor.

Порядок — **`lower(name) ASC`**. Это эквивалентный детерминированный ключ:
существующий partial UNIQUE index запрещает двум live siblings иметь одинаковое
`lower(name)` в одном owner/parent. Поэтому дополнительный tie-breaker id здесь
избыточен. Создание `Alpha`/`ALPHA` в одном родителе по-прежнему даёт 409; разные
родители/владельцы сохраняют независимые пространства имён. Ограничения create,
move, owner isolation, soft deletion и B3 count quota не менялись.

Cursor хранит версию формата, owner UUID, parent UUID/null и PostgreSQL key.
Owner/parent сверяются с запросом, но cursor **не является авторизацией** и не
нуждается в HMAC: SQL всегда ограничивает owner и проверяет live parent.
Повреждённый Base64/JSON, неподдерживаемая версия, неизвестные поля, trailing JSON,
несовпадающий scope, NUL и слишком большой cursor отклоняются с 400. Максимум
encoded cursor — 4096 bytes. Ошибки не раскрывают SQL или содержимое credentials.

Страница выбирается `WHERE lower(name) > cursor_key ORDER BY lower(name) LIMIT
limit+1`; лишняя строка нужна только для next-page indicator. Сервер загружает
не более **1001 metadata rows**, без дерева/offset/full-table materialization.
Ключ возвращается самим PostgreSQL (`lower(name)`), а не вычисляется Go:
Unicode case mapping и collation совпадают с индексом и условием продолжения.

Используется **существующий** `folders_unique_name_idx` из migration 000003:

```sql
(owner_id, COALESCE(parent_id, '00000000-0000-0000-0000-000000000000'::uuid), lower(name))
WHERE deleted_at IS NULL
```

Предикат совпадает с выражением индекса. Дополнительное `parent_id IS NULL` или
`parent_id=$2` сохраняет точное разделение root/children, включая возможный UUID
нулевого значения. Удалённые папки исключены. На реальном PostgreSQL проверяется
EXPLAIN ANALYZE **фактического SQL repository**, а не копии запроса: Index Scan по
этому индексу, без Sort, <=201 rows для запрошенных 200+1, в корне и внутри папки.
Новая SQL migration не требуется, schema остаётся **11**; readiness, backup и
migration policy B1/B2/B4 не изменялись.

### Семантика изменений между страницами

Каждый HTTP-запрос — отдельное live чтение. Snapshot consistency не обещается.
Insert после cursor может появиться на следующих страницах; insert до/на cursor
не появляется в этом обходе. Удалённые строки исчезают, в том числе cursor anchor:
его существование не требуется, позиция хранится в cursor. Rename/move меняют
ключ/членство и могут привести к пропуску или повтору объекта между запросами.
Для нового полного просмотра нужно начать без cursor. При смене DB collation
старый обход также следует начать заново. Это обычная семантика mutable keyset.

### Web UI

UI запрашивает **200** папок за страницу. `Show more folders` добавляет следующую
страницу и скрывается в конце; счётчик показывает количество загруженных папок.
Первый запрос не обходит всё дерево. Двойной вызов continuation не дублирует
запрос; после ошибки cursor сохраняется для retry. Generation текущего folder
view не позволяет позднему initial/continuation response попасть в другую папку.

В DOM остаются страницы, которые пользователь явно загрузил. Virtualization,
file-list pagination и оптимизация preview/download из A18 сюда не включены.
Менеджер browser sessions B4 не изменялся.

## A12: bounded visitors и cleanup

- Лимиты остаются **per-process, per RateLimiter instance**. Распределённого
  состояния нет, несколько app replicas не образуют один общий bucket.
- Максимум **10000** visitors. В заполненной map существующие IP продолжают
  использовать свои bucket и историю; новые IP отклоняются с прежним 429 и
  Retry-After. Активные bucket не вытесняются ради новых IP.
- Sweep выполняется синхронно под mutex не чаще **одного раза в минуту**,
  независимо от capacity. Один проход ограничен 10000 записями; между проходами
  каждый запрос не сканирует map. Добавлять goroutine/stop hook не потребовалось.
- Удаляется idle запись старше **10 минут**, только если bucket полностью
  восстановился. Это важно для редких лимитов с refill дольше idle TTL:
  удаление частично истраченного bucket иначе преждевременно выдаёт новый burst.
- `now` читается после получения mutex, чтобы ожидающий запрос не записал назад
  более ранний lastSeen. Тесты используют контролируемое время.
- B2 client IP/proxy/XFF code не менялся; regression и production smoke проверяют
  прежнюю защиту от spoofing.

Admission сознательно fail closed: большое число непрерывно активных IP может
закрыть вход новым IP до освобождения мест. Retry-After остаётся bucket hint, а
не обещанием освобождения capacity. Для штатных endpoint rates refill быстрее
idle TTL; для очень медленного bucket retention может быть дольше 10 минут.
Карта и token history остаются ограниченными по числу записей.

## A19: параметры и уже имевшиеся защиты

`NewTOTP(secret)` теперь явно использует **SHA1 / 30 секунд / 6 digits**. Удалены
неработающие поля period/digits и service period. Generate, Validate, MatchedStep
и enrollment URL используют те же параметры. Secrets, authenticator enrollment,
скошенное окно +/-1 step и DB replay counters B4 не меняются. Несуществующей
поддержки нестандартных параметров больше не заявляется. Изменён только Go API
пакета internal, HTTP auth API остаётся совместимым.

Конфигурация:

| Параметр | Допустимые значения | Default |
|---|---|---|
| MAX_UPLOAD_BYTES | 1 byte..1099511627776 bytes (1 TiB) | 1 GiB |
| ACCESS_TOKEN_TTL | 1s..24h | 15m |
| REFRESH_TOKEN_TTL | 1s..8760h (365 дней) | 720h |
| REFRESH_FAMILY_MAX_AGE | 1s..8760h; прежний B4 absolute max сохранён | 720h |

1 TiB — явный поддерживаемый operator cap, значительно ниже int64 boundary.
Staging budget по-прежнему должен покрывать max upload; увеличение размера требует
согласованной настройки storage, journal и ingress budgets. Это tightening для
экстремальных старых настроек: >1 TiB, слишком длинные или subsecond token TTL
теперь отклоняются при запуске. Нормальные defaults/dev Compose сохраняются.
Max size проверяется и общим config, и upload.Policy для прямого использования
pipeline. `+1`, `+4 MiB` и reservation charges для разрешённых размеров безопасны.

Повторно не переписывались уже существующие защиты:

- B1: body-size guard `MaxInt64 - multipartSlack` в handler;
- A02/B1: точный расчёт transfer budget через big.Int, проверка суммы duration;
- текущий receiver читает лишний byte отдельно, без `maxUpload+1`;
- B3: staging/disk sums проверяются через subtraction, SQL SUM reservations —
  numeric с clamp, quota arithmetic — под owner lock;
- shares: TTL <=90 дней проверяется **до** умножения seconds на time.Second;
- B4: absolute family expiry/reuse retention/version revocation не менялись.

Новые boundary tests подтверждают безопасный отказ для MaxInt64 и arithmetic
edges, включая точное `staging + minFree = MaxInt64` и отказ при +1; share TTL
MaxInt64 отвергается прежним кодом без новой реализации.

PUBLIC_BASE_URL валидируется в dev и production: абсолютный HTTP(S) URL, непустой
валидный IP/ASCII hostname (IDN в punycode), port 1..65535, без userinfo, query,
fragment, opaque URI, raw whitespace/backslash. Path prefix сохраняется; root slash
нормализуется прежним loader. HTTP разрешён для dev, HTTPS обязателен в production.
URL validation не выполняет DNS запросы/SSRF и не подтверждает доступность origin.
Trusted proxy требования B2 остаются отдельной обязательной проверкой production.

README использует `read -r -s`, shell variable, builtin printf в stdin и `unset`.
Literal password больше не предлагается ни в аргументах, ни в stdin pipeline.
Новые runtime dependencies и секреты не добавлялись.

## Проверки

Среда: Arch Linux, Go 1.27.3, Docker 29.9.3, Compose 5.7.0, системный Chromium.
Docker использовал только Testcontainers и случайные отдельные Compose projects,
временные volumes и тестовые секреты. data/, пользовательские секреты и реальные
volumes не изменялись.

| Проверка | Результат |
|---|---|
| `go test -mod=readonly ./...` | PASS |
| `go test -mod=readonly -race ./...` | PASS |
| `go vet -mod=readonly ./...` | PASS |
| Полный `go test -mod=readonly -tags=integration ./test/integration ./cmd/app -count=1 -timeout=8m` (PG17) | PASS |
| `GOCLOUD_TEST_POSTGRES_IMAGE=postgres:16-alpine go test -mod=readonly -race -tags=integration ./test/integration -run 'TestB5\|TestB4\|TestOTP\|TestAuth' -count=1 -timeout=5m` | PASS |
| PG17 целевые `TestB5`: 1001/5000/5001 root и children, scope, collation, live pages, index plan | PASS |
| Chromium `test/acceptance/b5_browser.py`: 4 B5 + 11 B4 сценариев | PASS |
| Python B2 regression tests (11), dev/prod Compose contracts | PASS |
| Docker build `gocloudengine:b5-test-20261107` | PASS |
| B2 production smoke: TLS, grants, XFF, readiness, backup/restore SHA-256 | PASS |
| Dev Compose smoke: migration, upload/download/share, worker lifecycle | PASS |
| `git diff --check` | PASS |
| Единый browser E2E через настоящий Go/PostgreSQL/TLS backend | SKIP: Chromium проверяет shipped JS с HTTP fixture, реальные HTTP API/SQL проверены отдельно |
| Firefox/Safari/mobile browser | SKIP: доступный harness использует Chromium |

SQL tests дополнительно проверяют owner isolation, удалённого/чужого родителя,
удалённые siblings, case-insensitive conflict, сложные Unicode names, default/max
limit и некорректный cursor. Страницы продолжаются после удаления anchor и
вставок с обеих сторон cursor. Listing работает и на legacy данных сверх B3
count cap. Новых SQL concurrency-протоколов B5 не добавляет; B3/B4 barrier tests
входят в PostgreSQL regression suite.

Browser tests загружают 5001 папку по кнопке (26 запросов), исключают eager tree
fetch, дублирование continuation, ошибки retry и stale navigation responses.
Все 11 B4 Web Locks/storage/logout/account-switch tests наследуются и запускаются
тем же harness. Для воспроизведения: Python venv с `playwright`, системный Chromium,
`python test/acceptance/b5_browser.py`; путь можно задать CHROMIUM_PATH.

## Benchmarks до/после

Команда для обеих версий одинакова:

```sh
go test -mod=readonly ./internal/httpx -run '^$' -bench '^BenchmarkRateLimiter$' \
  -benchmem -benchtime=300ms -cpu=1,4 -count=3
```

CPU: AMD Ryzen 5 5500, linux/amd64. Baseline снят на коде B4 до изменения Allow.
Медианы трёх запусков. Фиксированные часы исключают scheduled sweep и измеряют
именно steady-state full-map path; rate.Inf исключает ограничения нагрузки самим
bucket. Это microbenchmark метода, не прогноз HTTP throughput. Production добавляет
стоимость time.Now; редкий sweep всё ещё делает до 10000 проверок под mutex.

| Сценарий | До, ns/op | После, ns/op | До/после |
|---|---:|---:|---:|
| `keys=1000/parallel=false` | 41.66 | 42.11 | 1.0x |
| `keys=1000/parallel=false-4` | 41.54 | 42.26 | 1.0x |
| `keys=1000/parallel=true` | 42.14 | 42.27 | 1.0x |
| `keys=1000/parallel=true-4` | 56.43 | 59.82 | 0.9x |
| `keys=10000/parallel=false` | 176902 | 49.68 | 3560.8x |
| `keys=10000/parallel=false-4` | 174865 | 50.05 | 3493.8x |
| `keys=10000/parallel=true` | 175759 | 50.78 | 3461.2x |
| `keys=10000/parallel=true-4` | 180046 | 70.29 | 2561.5x |
| `full/new_key_denied` | 173477 | 24.06 | 7210.2x |
| `full/new_key_denied-4` | 172669 | 23.68 | 7291.8x |

Steady-state allocations: 0 allocs/op. Суффикс `-4` — GOMAXPROCS=4; остальные строки — 1.
На заполненной карте линейный проход больше не выполняется для каждого запроса.
На 1000 ключах стоимость сопоставима с baseline; небольшие различия — цена clock
under lock, contention и измерительный шум.

## Self-review и ограничения

Одна целевая итоговая самопроверка выполнена. Регрессионный тест подтвердил
преждевременный reset медленного bucket при idle eviction; cleanup дополнен
проверкой полного refill. Повторного общего security review не проводилось.

Ограничения: live pages не являются snapshot; UI DOM растёт с явно загруженными
страницами; rate limits локальны процессу и admission новых IP может ждать
освобождения capacity; periodic sweep сохраняет короткий общий mutex hold.
Существующие B4 риски plaintext TOTP/localStorage не менялись. Настройки за новыми
границами требуют изменения оператором перед запуском. Новых миграций нет.

Итог: **B5 IMPLEMENTED**. Перечисленные проверки завершены успешно; SKIP явно отмечены.

## Изменённые файлы

- `.env.example`
- `README.md`
- `docs/B5_IMPLEMENTATION.md`
- `internal/auth/service.go`
- `internal/auth/service_test.go`
- `internal/auth/totp.go`
- `internal/auth/totp_test.go`
- `internal/config/config.go`
- `internal/config/contracts_test.go`
- `internal/config/public_url.go`
- `internal/files/file.go`
- `internal/files/folder_cursor.go`
- `internal/files/folder_cursor_test.go`
- `internal/files/folder_handlers.go`
- `internal/files/folder_service.go`
- `internal/files/folder_service_test.go`
- `internal/files/repository.go`
- `internal/files/service_test.go`
- `internal/httpx/ratelimit.go`
- `internal/httpx/ratelimit_benchmark_test.go`
- `internal/httpx/ratelimit_capacity_test.go`
- `internal/resource/limits_test.go`
- `internal/shares/service_test.go`
- `internal/upload/policy.go`
- `internal/upload/policy_test.go`
- `internal/web/static/js/app.js`
- `internal/web/templates/index.html`
- `test/acceptance/b5_browser.py`
- `test/integration/b5_pagination_test.go`
- `test/integration/otp_test.go`
