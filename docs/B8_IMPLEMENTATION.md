# B8 — final improvements

## B8.1: A19 verification и подготовка A18

База: `main` после merge PR #1, **833241b**; ветка `b8-final-improvements`.
Дерево перед работой чистое. **READY FOR REVIEW для B8.1. B8 не завершён**:
A18 остаётся открытой до реализации и измерений B8.2. Общий аудит B1–B7,
PostgreSQL/Docker/browser suites и release pipeline не повторялись.

### Что уже исправлено до B8

| Требование A19 | Актуальный код и поведение |
|---|---|
| TOTP period/digits | B5 удалил неработающий параметр: `NewTOTP(secret)`, без period/digits options. SHA-1, 30 seconds, 6 digits согласованы в generation, enrollment URL и MatchedStep |
| TOTP replay | B4 сохраняет принятый timestep через PostgreSQL. Login/enrollment используют MatchedStep и атомарные auth-store операции; B8.1 их не меняет |
| MaxUploadBytes | Config и upload.Policy ограничивают размер 1 byte..1 TiB. Default 1 GiB, staging должен покрывать upload. Handler отдельно защищает прибавление 4 MiB slack; policy проверяет duration sums и transfer arithmetic |
| Reservations/арифметика | B3 проверяет суммы staging/free bytes и inode reserve; journal quota sums ограничиваются до int64, размеры резервируются до writer. Прибавление +1 для проверки EOF не может переполниться при supported 1 TiB; boundedReader отдельно обнаруживает лишний байт |
| PublicURL | Абсолютный HTTP(S), валидные host/port, без userinfo/query/fragment/whitespace/backslash. Production требует HTTPS; HTTP dev и path prefix сохранены |
| Auth TTL | Access 1s..24h; refresh и family max age 1s..365d. Duration parser отвергает overflow; family rotation не продлевает абсолютный lifetime |
| Остальные настройки | B3 bounded upload/Argon concurrency, safe disk arithmetic; upload budget sums защищены; retention/janitor/shutdown должны быть положительными и помещаться в time.Duration. Произвольные новые caps на retention/quotas вне A19 не вводились |
| README passwords | Оба примера используют скрытый интерактивный `read -r -s`, передачу переменной через stdin и unset. Literal password в command history не предлагается |

Проверены `internal/auth/totp.go`, `internal/config/{config,public_url}.go`,
`internal/upload/policy.go`, `internal/resource/limits.go`, upload handlers,
auth callers и README. Исходный аудит в IMPROVEMENT_PLAN описывает состояние
до B5. **Повторное исправление production-кода не потребовалось**. Не добавлены
параметры периода, per-account formats, migrations или новые defaults.

### Изменения B8.1

`internal/auth/totp_test.go`:

- Table-driven SHA-1 vectors из [RFC 6238 Appendix B](https://www.rfc-editor.org/rfc/rfc6238#appendix-B),
  усечённые до поддерживаемых шести цифр, включая leading zero и время после 2038.
- Границы skew ±1 step с точностью до наносекунды: future-window start, текущий
  шаг, previous-window end и отказ за обеими границами. Проверяется **исходный
  timestep кода**, который должен быть записан для replay protection.
- Standard 30s/6 digits и коды генераторов 15s/60s/8 digits на выбранном fixed
  timestamp. Нестандартный period не является поддерживаемым API. Нельзя
  утверждать, что код другого периода всегда отвергается: короткие коды могут
  совпасть или попасть в стандартное skew window; тест не делает такого обещания.
- Malformed/wrong codes: пустой, неверная длина, whitespace, letters, Unicode,
  deterministic invalid code. Negative assertions больше не зависят от случайного
  secret; library comparison использует один fixed clock, без гонки на границе 30s.

`internal/config/contracts_test.go` дополнен cases для int64 under/overflow,
non-integer sizes, максимального representable duration и overflow TTL/maintenance
durations, DNS label/host length boundaries и сохранения deployment prefix при Load.
Существующие B5 tests покрывают max upload, auth TTL min/max, malformed URL и
production HTTPS. Эти тесты сохранены; upper limits повторно не менялись.
Новые cases собраны с существующими contract tests. Поправлена группировка imports
этого файла, убрано одно известное goimports замечание. Lint baseline не изменён.

Production TOTP secrets, enrollment URL, allowable skew, persisted replay state,
session security, upload protocol, quotas, HTTP API и конфигурационные defaults
остались прежними. README уже выполняет требование и не переписывался.

### Фактические проверки B8.1

Команды выполнялись последовательно, `GOMAXPROCS=2`, `go test -p 2`;
логи — ignored `artifacts/b81/`, final-summary.json и логи соответствующих групп.

| Проверка | Результат | Wall time |
|---|---|---|
| `go test -mod=readonly -p 2 -count=1 ./internal/auth ./internal/config` | **PASS** | 1.769s |
| `go test -mod=readonly -p 2 -race -count=1 ./internal/auth ./internal/config` | **PASS** | 6.761s |
| `go vet -mod=readonly -p 2 ./internal/auth ./internal/config` | **PASS** | 0.124s |
| TOTP group `-run '^TestTOTP' -count=30 ./internal/auth` | **PASS**, deterministic repetitions | 0.310s |
| Existing upload `TestPolicyBudgetsAndOverflow` / `TestSupportedUploadSizeBoundaries` | **PASS**, `go test -mod=readonly -p 2` | 0.492s |
| Full lint baseline gate | **PASS**, 402 known, **0 new**, gate exit 0. Full legacy lint exit 1 ожидаем | 0.784s |
| First lint attempt | **FAIL исправлен**: новый test file переместил существующий package-comments diagnostic на новый filename. Cases перенесены в имеющийся contracts_test.go; baseline/exclusions не менялись | 6.231s |
| `git diff --check` | **PASS** | — |
| PostgreSQL / Docker / browser / release reruns | **SKIP**, не нужны для test-only A19 changes и анализа A18 | — |
| Большие browser files: peak RAM/temp disk/time-to-save | **SKIP**, измерения и acceptance принадлежат B8.2 | — |

## A18: установленное текущее поведение

| Участок | Наблюдение | Ограничение |
|---|---|---|
| `app.js: downloadFile` | fetchWithAuth → `res.blob()` → object URL → anchor click → revokeObjectURL | Save запускается после полной загрузки. Нет собственного AbortController/cancel UI. Конкретный RAM/temp-disk overhead не измерен |
| `isPreviewable` / `openPreview` | Фильтр только по MIME image/* или PDF, затем целый Blob | Нет byte/pixel/page/canvas resource admission. Metadata size отображается, но не ограничивает preview |
| `loadPDF` | Blob → arrayBuffer → Uint8Array → PDF.js data mode | До открытия PDF нужны все bytes; есть ArrayBuffer allocation. Blob storage/copies и peak process memory зависят от браузера |
| Preview cleanup | AbortController, closePreview abort, PDF task/render destruction и object URL revoke уже существуют | Отмена может прекратить fetch, но не гарантирует немедленный interrupt начатого blob.arrayBuffer или blocked browser/FS operation |
| `fetchWithAuth` | До первого fetch выполняется Request.clone; при 401 ровно один retry через CloudSession с epoch guard | Для multipart заранее остаётся запасная ветвь body. Не существует File/body factory для пересоздания после refresh |
| `uploadFiles` | Последовательные File → FormData → fetch; нет file.arrayBuffer в JS и нет chunk/resume protocol | Browser управляет передачей File; не доказана конкретная memory bound. Нет upload AbortController/cancel button, client-side max-size admission или progress callback |
| Server upload | Streaming multipart и boundedReader, deadlines/cancellation, B3 reservations, A02 journal | 1 GiB default / 1 TiB supported config — не browser memory guarantee; staging/quota/disk/ingress budgets могут запретить меньший файл |
| Server download | Seekable reader и ServeDownload сохраняют GET/HEAD/Range и lifetime | До 12h total, 30s write idle. Acquisition context не является transfer lifetime; blocked FS read не обещает мгновенную отмену |

[Fetch body cloning](https://fetch.spec.whatwg.org/#concept-body-clone) и
[Streams tee](https://streams.spec.whatwg.org/#rs-tee) объясняют риск очереди
непрочитанной ветви. **Не утверждается**, что каждый Chromium/FormData upload
обязательно держит весь файл в RAM: UA может использовать file-backed source.
Нужны измерения одновременно JS heap, renderer/worker RSS и временного диска.
Существующий B7 E2E проверяет маленькие image/PDF и upload с лимитом 1 MiB;
он не доказывает приемлемое потребление ресурсов на GiB uploads/downloads.

## B8.2: рекомендуемый минимальный план

Это **проект следующей итерации**, ни одна функция ниже в B8.1 не реализована.
Новые протоколы и параметры не выдаются за действующие гарантии.

### 1. Native download с узкой capability

- Добавить authenticated POST `/api/v1/files/{id}/download-ticket`. Обычный
  Bearer JWT передаётся только header-ом, проверяются active file/owner и живая
  session family. Клиент получает relative same-origin download URL.
- Ticket — 32 случайных bytes, отдельный от JWT/share/refresh credential;
  хранить только SHA-256. Предпочтительный shared-state вариант — маленькая
  PostgreSQL таблица со scoped owner/file/family/security-version/MFA, expiry
  и used marker. Это потребует одной новой migration (после текущей 12),
  runtime DML grants и bounded cleanup; upload journal не используется.
- Предложение для первого контракта: 60s на начало, одна успешная GET redemption,
  bounded issuance (например, 1000 unexpired rows globally / 10 per owner,
  atomic admission и indexed expiry cleanup). Values подлежат отдельному review.
  DB недоступна / COMMIT результата неясен — отказ без stream и без blind retry.
- Redemption `/dl/{ticket}` повторно проверяет файл, owner, family revocation,
  security version/MFA и expiry. Сейчас AccessVerifier возвращает только userID:
  потребуется узкий verified-session API на базе существующей проверки,
  **не unverified JWT decode** и не ослабление B4. Все DB locks отпускаются до
  длинной передачи; далее существующие storage reader и ServeDownload.
- Native anchor/browser download получает attachment напрямую, без JS Blob.
  Существующий authenticated content API остаётся для CLI/API и PDF ranges.
  Ticket lifetime ограничивает начало, а не длительность уже принятой передачи;
  сохраняются B1 download deadlines. HEAD не расходует ticket; первый GET может
  быть Range. Строгая одноразовость означает, что автоматический native resume
  с тем же ticket не обещается: после обрыва нужен новый authorized ticket.
- Обычный access JWT **никогда не помещать в URL**. Capability URL тоже secret:
  no-store, no-referrer, приложение/proxy/error/diagnostic log redaction,
  без localStorage и analytics; delete/logout/account switch перед redemption
  должны закрывать доступ. Не использовать долговечную share-ссылку как download
  ticket и не расходовать share count quota на каждое скачивание.

Основные files: files handlers/service + отдельный ticket repository, auth verified
session accessor, router/logger rules, app.js и необходимые grants/migration.
Это ограниченное дополнение download path, не замена auth или A02/B3.

### 2. Bounded preview и PDF ranges

- Предложенные initial caps: image 16 MiB, PDF 32 MiB, image/canvas максимум
  16M pixels. Это **не текущие defaults**; значения подтвердить измерениями.
  При превышении показать native Download вместо попытки полного preview.
- Проверять metadata до fetch, затем Content-Length, а главное — фактический
  byte count в bounded response reader. При N+1 bytes cancel stream/abort.
  Только metadata/header нельзя считать доказательством лимита.
- Убрать PDF Blob→ArrayBuffer pipeline: bounded range transport через существующий
  authenticated content API и PDF.js range API. Chunk, например, 64 KiB,
  bounded concurrency, проверка 206/Content-Range/общего размера; неожиданный
  200 не должен превращаться в unbounded full download. Сохранять общий byte cap.
- Range requests должны проходить ту же CloudSession координацию refresh,
  captured epoch и AbortController. Close/logout/account switch отменяют chunks,
  render и loading task. Сохранить PDF.js 6.5.438, CSP и defensive options.
  Range loading само по себе не ограничивает все PDF.js caches/decoded objects;
  byte/pixel caps и memory measurements всё ещё обязательны.

### 3. Upload replay и cancellation без изменения multipart API

- При старте фиксировать File, folder ID, URL и session epoch. Для каждого
  допустимого fetch attempt создавать свежую FormData из исходного File;
  не сохранять заранее Request.clone для большого body.
- Retry только один раз после auth 401 с сохранённым account/epoch, используя
  результат существующего Web Lock refresh. Проверить на real backend, что такой
  401 произошёл до upload admission. Network/timeout/неопределённый COMMIT не
  означает разрешение автоматически повторить POST; A02 resolution сохраняется.
- Передавать AbortSignal от cancel UI через api/fetchWithAuth/retry. Отмена
  запрещает retry даже если refresh поздно завершился. Existing sequential batch
  сохраняется. Не вводить chunked/resumable wire protocol и не трогать reservations.
- Добавить backward-compatible способ сообщить UI configured max upload, чтобы
  отвергать слишком большой File до отправки; серверная проверка остаётся решающей.
  FormData/File не является доказательством ограниченной memory во всех browsers.

### 4. Приёмка B8.2

- Real Go/PostgreSQL tests: ticket owner isolation, expiry, same-ticket concurrent
  redemption exactly once, revoked family/factor changes, deleted file, bounded
  admission/GC, lost COMMIT fail-closed, отсутствие capability в logs. Без fake
  SQL concurrency и sleep; только изолированная БД/storage.
- Chromium E2E: download event до EOF (серверный event barrier), большие bytes
  и SHA-256, отсутствие download `.blob()`, native cancel и reader cleanup.
  Явно зафиксировать ограничения one-use resume и user-facing ошибки.
- Preview tests: oversize metadata/header/фактический stream, compressed image
  dimensions, canvas caps, PDF Range 206/invalid 200, token expiry между chunks,
  close/logout и отсутствие фоновых requests после cancellation.
- Upload tests: large File без eager clone, forced 401 + ровно один refresh,
  две вкладки, свежая multipart body с тем же File/target, cancel до/после refresh,
  неизвестный исход upload без автоматического POST replay; B3 budgets/A02 intact.
- Небольшие bounded payloads — в обычном CI; отдельный opt-in profile минимум
  1 GiB для peak JS heap + renderer/PDF worker RSS, temp/profile disk, time to
  download start/save completion и cleanup после cancel. Не подменять browser
  memory measurement размером JS heap или наличием HTTP streaming на сервере.

Оставшиеся риски: capability URL leakage/replay policy, PDF caches и decompression,
UA-specific FormData buffering, native download error/resume UX и реальные memory
показатели. До их проверки **A18 и B8 остаются незавершёнными**.

Одна целевая self-review B8.1: clock/window semantics, фиксированный production
format, config boundary coverage, отсутствие новых lint exclusions и distinction
между наблюдениями A18 и будущими гарантиями. Commit/push/merge/release не выполнялись.
