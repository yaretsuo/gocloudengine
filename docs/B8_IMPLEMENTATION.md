# B8 — final improvements

## B8.2: native download, bounded preview и безопасный multipart replay

База этой работы: **8d2a9d4**, ветка `b8-final-improvements`; перед изменениями
дерево чистое. **READY FOR HOST VALIDATION**, не завершение B8. Хостовые PostgreSQL 16/17 и B5 Chromium
подтверждены ниже; исправленный native measurement требует повторной приёмки. B1–B7 повторно не аудировались.
SQL schema остаётся **12**; migrations, upload journal, reservations, dependency
versions, vendored assets и security gates не изменены.

### CI #22, HEAD e04c035: PDF native download interrupted — BLOCKED

Ветка `b8-final-improvements`, дерево перед этой работой чистое. По предоставленному
`e2e.log` CI #22 прежние tests, включая большой native download и browser cancel,
прошли; `test_pdf_preview_module_lifecycle_and_download` получил download event,
но `Download.path()` завершился **canceled**. Всего 6 tests / 70.010s / 1 error.
Arch Chromium 156.0.8078.79 проходит все 6. **Непосредственная причина прерывания
в CI ещё не установлена. B8 BLOCKED до нового диагностического запуска.**

Подтверждено по актуальному коду:

- Preview закрывается **после** `path()` и сравнения полного PDF; нормальный
  context cleanup выполняется после метода test. В PDF test нет вызова
  `download.cancel()`. Это исключает явное раннее закрытие самим test, но не
  произвольный browser/page/context crash/navigation, которых в старом trace нет.
- Pinned Playwright `_onDownloadProgress` преобразует **любое** browser state
  `canceled` в generic `"canceled"`. Сообщение не доказывает пользовательский cancel
  и не сообщает HTTP status/interrupt reason. Download event — не completion.
- CI B7 runner не получает CHROMIUM_PATH из предыдущего shell step: export не
  переносится между Actions steps. При `headless=True` и без executable override
  установленный Playwright выбирает **chromium-headless-shell**. Arch-команда
  использует полный system Chromium с другим patch version. Диагностика теперь
  проверяет actual binary kind через CDP, а не только строку версии.
- Native GET атомарно расходует ticket, HEAD не расходует; expiry — min(60s,
  исходный access expiry). В E2E access TTL намеренно **2s**, JWT exp округлён до
  seconds. Задержка между issuance/redeem и автоматический повторный GET являются
  проверяемыми гипотезами, **не установленной причиной этого CI run**.
- MIME/disposition берутся из существующего file handler: application/pdf,
  attachment, no-store; ServeDownload сохраняет B1 deadlines, HEAD/Range, reader
  Close. Логики cookies/CSRF здесь нет: auth transport прежний Bearer.

Полного сетевого trace/server completion из run #22 локально нет; GitHub CLI
не установлен, GitHub API через доступный web tool недоступен. Sandbox ограничения
Docker/TCP/Chromium известны по предыдущим проверкам, обходов не предпринимали.
Менять TTL, retries, browser default или production handlers без этих данных
было бы предположительным исправлением. **Такие изменения не сделаны.**

#### Диагностическое исправление и защита проверки

Новый `test/acceptance/b8_download_evidence.py` включён только в PDF E2E и пишет
`artifacts/browser/pdf-download-evidence.json`, который уже попадает в существующий
`chromium-evidence` upload. Данные bounded, с whitelist/redaction:

- HTTP request/status/extra-info/finished/failed, Range presence/bounds, MIME,
  attachment, Content-Length, cache flags; одинаковые capability URL получают
  одинаковые **локальные aliases**, без значения ticket или его hash в JSON.
- Из Authorization header ticket POST извлекается **только числовой JWT exp**
  (unverified diagnostics, никогда не auth). Token/subject/refresh/body не пишутся.
  Есть request wall clock и server end timestamp/duration для проверки expiry.
- Page download events, browser progress (если доставляется этому CDP session),
  navigation/close/crash/context close/browser disconnect, JS error **type**,
  console error presence, preview/session state, epoch **change boolean** и
  user-activation/click signals. Нет raw URL, headers, filename, exception text,
  stack, localStorage dumps или page content. Performance.now только для одного
  page; его значения не сопоставляются между вкладками как общий clock.
  Click/epoch signals доставляются через неблокирующий Playwright binding.
  После failed download и в callback нового popup нет `page.evaluate`: отсутствие
  JS execution context не должно задерживать запись failure и обычный cleanup.
- Numeric Download.Interrupt histogram snapshots before/after, best effort.
  Отсутствующий CDP/histogram явно unavailable; пустой результат не означает,
  что прерывания не было. Network ERR_ABORTED может быть нормальным handoff в
  download manager и сам по себе не доказывает неуспех скачивания.
- Whitelist Go request/error records из отдельного log fd, без user IDs,
  remote/SQL/error text. Request IDs заменяются согласованными local aliases.
  После уже существующего graceful stop Go report завершается с
  `server_quiescent=true`: late handler completion не теряется, а logs следующего
  test process не смешиваются. Ограничение log size отмечается truncation flag.

Не включены raw Playwright trace/HAR/DEBUG protocol dumps: они сохраняют credentials.
Диагностика не меняет routes, responses, download behavior, cache, TTL или CSP.
`download.failure()` ожидает тот же completion, что и `path()`; cancelled остаётся
FAIL, **не retry/skip**. При успехе по-прежнему проверяются **реальный artifact path
и все bytes PDF**. Page/context cleanup помечен отдельной phase после результата.

Regressions:

- Python: event → canceled обязан падать и не запрашивать path; success ждёт
  completion; status/replay/expiry и server completion коррелируются без secrets;
  extra-info до request сохраняется; server generation заморожен; bounded output,
  lifecycle и optional histograms не выводят injected credentials.
- JS: закрытие PDF preview уничтожает только viewer task, не отменяет отдельный
  pending native ticket; один POST/anchor, после закрытия PDF state пустой.
  Это проверка исключаемой гонки, **не выдуманный regression test неизвестного
  browser root cause**. Специфический root-cause test ещё потребует CI evidence.

| Проверка этого изменения | Результат |
|---|---|
| Go unit auth/downloads/files/httpapi/web | **PASS**, 2.369s |
| Targeted Go race tickets/native cancellation/B1 buffered flush | **PASS**, 1.823s |
| Go vet затронутых auth/files/http пакетов | **PASS**, 0.164s |
| JS/PDF/session | **PASS**, **31 tests**, 0.365s wall |
| Python evidence regressions | **PASS**, 9 tests, 0.084s wall |
| Existing cancellation / metrics regressions | **PASS**, 7 + 12 tests |
| Python syntax / embedded observer JS syntax (2 scripts) / `git diff --check` | **PASS** |
| Real Chromium / PostgreSQL / remote GitHub run | **SKIP локально / INCOMPLETE**, sandbox/remote availability; прежние SQL/security gates не ослаблялись |

#### Точное воспроизведение, без замены CI проверки

Использовать pinned `.venv`; если bundled browser отсутствует, на хосте выполнить
`.venv/bin/python -m playwright install chromium` (CI предварительно запускает
`python -m playwright install-deps chromium` после выбора подписанного
официального Ubuntu-зеркала, с ограниченными APT-повторами).
Запуски последовательные. Новый JSON перезаписывается: сохранять отдельно между
сравнениями; каждый запуск сохраняет свой nonzero exit при ошибке.

```bash
cd /home/yaretsuo/gocloudengine
# Точный default CI выбор: bundled headless shell, не system Chromium.
env -u CHROMIUM_PATH -u GCE_TEST_BINARY -u DEBUG -u PWDEBUG GOMAXPROCS=2 GOFLAGS='-mod=readonly -p=2' .venv/bin/python test/acceptance/b7_e2e.py RealBackend.test_pdf_preview_module_lifecycle_and_download
# Тот же полный CI порядок, включая предыдущий native cancellation test.
env -u CHROMIUM_PATH -u GCE_TEST_BINARY -u DEBUG -u PWDEBUG GOMAXPROCS=2 GOFLAGS='-mod=readonly -p=2' .venv/bin/python test/acceptance/b7_e2e.py
# Отдельный differential, полный bundled Chromium той же Playwright version.
B8_FULL_CHROMIUM="$(.venv/bin/python -c 'from playwright.sync_api import sync_playwright; p=sync_playwright().start(); print(p.chromium.executable_path); p.stop()')"
env -u GCE_TEST_BINARY -u DEBUG -u PWDEBUG CHROMIUM_PATH="$B8_FULL_CHROMIUM" GOMAXPROCS=2 GOFLAGS='-mod=readonly -p=2' .venv/bin/python test/acceptance/b7_e2e.py RealBackend.test_pdf_preview_module_lifecycle_and_download
# Отдельный system-browser differential Arch, baseline пользователя.
env -u GCE_TEST_BINARY -u DEBUG -u PWDEBUG CHROMIUM_PATH=/usr/bin/chromium GOMAXPROCS=2 GOFLAGS='-mod=readonly -p=2' .venv/bin/python test/acceptance/b7_e2e.py RealBackend.test_pdf_preview_module_lifecycle_and_download
```

В **GitHub browser job** после существующих setup/Playwright install нужные команды:
`env -u CHROMIUM_PATH GOMAXPROCS=2 GOFLAGS='-mod=readonly -p=2' python test/acceptance/b7_e2e.py RealBackend.test_pdf_preview_module_lifecycle_and_download`
и прежний полный `python test/acceptance/b7_e2e.py`. Выбор CI browser не изменён;
сравнение с full browser не заменяет прохождение default job.
Workflow уже сохраняет JSON при fail; новых permissions/secrets/jobs не нужно.
Rerun старого e04c035 не добавит эту незакоммиченную диагностику: нужен CI на SHA,
содержащем изменения, после их проверки и публикации пользователем.

До нового JSON нельзя объявлять expiry/reuse/browser handling доказанной причиной,
а удачный одиночный rerun с observer не доказывает устранение гонки. Нужны причина,
узкая правка, её regression и полный успешный GitHub E2E. В этой итерации изменены
только `b7_e2e.py`, новый evidence helper/test, JS test и этот документ.
Production Go/JS, SQL migrations, dependencies, TTL/timeouts/security gates и CI
browser configuration не менялись. Commit/push/merge/release не выполнялись.

### Последняя хостовая приёмка и оставшийся native cancellation test

По результатам **Arch Linux, сообщённым пользователем**: PostgreSQL 16/17
integration **PASS**, B5 Chromium **16/16 PASS**, полный прежний real backend E2E
**5/5 PASS**, native download **64 MiB и 1 GiB PASS**, Go race/vet **PASS**,
JS/PDF/session **30/30 PASS**, lint **401 known / 0 new**. Ошибки определения
profile и отсутствующего `--enable-automation`, описанные в истории ниже,
устранены. Повторять эти тяжёлые проверки для добавления одного теста не стали.
Артефакты измерений этих хостовых запусков здесь не предоставлены: конкретные
peak RSS/disk/timing values и сравнение со старым Blob flow не выдумываются.

Добавлен **шестой**, ещё не исполненный на хосте:
`RealBackend.test_native_download_cancel_closes_go_reader` в существующем
`b7_e2e.py`. Он автоматически запускается прежней CI-командой всего E2E suite.
**READY FOR HOST VALIDATION; B8 не завершён до этой проверки.**

#### Как гарантируется активная передача и доказывается cleanup

- Тот же isolated PG17/tmpfs, Go CLI backend, временный storage, реальная user
  session, mint/redeem ticket и shipped app.js. SQL/auth/API responses не mocked.
  Общий seed helper сохраняет прежний алгоритм metadata/SHA-256 для sparse blob.
- Только в новом тесте браузер работает через временный **loopback reverse proxy**
  (`b8_cancel.py`). Proxy пересылает реальные requests/auth/attachment headers в
  этот Go backend; обычные API/static responses не ограничивает искусственно.
  Для одного выбранного native GET receiving window ограничен, после **64 KiB**
  payload стоит event barrier: больше body не читается и не пересылается.
  Источник — **1 GiB sparse file**, а не полный JS/Python buffer; hashing streaming.
  Browser может резервировать место под advertised size: это не disk benchmark.
- До `download.cancel()` проверяются native download event, установленный barrier,
  отсутствие его завершения и **один всё ещё открытый Go file descriptor** с
  `0 < position < file size`. FD определяется по реальному `server.pid` и
  device+inode, а не по имени процесса или предположительному path.
- `download.cancel()` должен дать `download.failure() == "canceled"`. Proxy
  обязан увидеть настоящий TCP EOF/reset браузера. **В этот момент, до закрытия
  upstream**, ещё раз проверяется активный Go reader до EOF. Если исходный файл
  уже закончился/reader закрыт, fixture отклоняется, а не засчитывает лёгкий PASS.
- Только после browser disconnect proxy закрывает upstream. Требуются **новое
  `IN_CLOSE_NOWRITE` на inode blob** и отсутствие matching fd в `/proc/GoPID/fd`.
  Watch устанавливается после seed/hash, поэтому Python hashing не порождает
  засчитываемое close event. File stats/proc fdinfo не открывают сам blob.
  Предыдущий close, например от HEAD, не засчитывается: требуется увеличение
  close counter именно после отмены, без новых opens.
- Передача ограничена prefix bytes, proxy видит ровно один native GET, дальнейших
  bytes нет. `/api/v1/me` остаётся 200; replay использованного ticket — 404, без
  повторного открытия storage. Replay error body не буферизуется целиком.
- Все эти assertions выполняются **до teardown**. Timeout/ранний EOF/ошибка
  проверки могут закрыть upstream как аварийный cleanup, но никогда не PASS:
  обязательны browser disconnect flag, отсутствие fixture error и actual inode
  close. Barrier timeout **20s**, а observed cancel должен быть раньше **25s**
  от native request start: результат не объясняется B1 write-idle deadline 30s.
  Production B1 hard/idle budgets и auth/download/upload/PDF не изменены.
- Diagnostics содержат только status, byte/request counts, elapsed, stage flags
  и тип ошибки; нет URL, tickets, Authorization, email/password. Proxy access
  logging отключён. Cleanup ограничен его собственными sockets/threads/tempdir.

Это настоящий browser→proxy→Go→PostgreSQL/storage сценарий, **не DOM fixture**;
proxy является контролируемым сетевым барьером. Он проверяет **HTTP/1 loopback**:
отдельного доказательства отмены через production TLS ingress/HTTP/2 не заявляет.
Linux inotify и доступ к `/proc` обязательны; их недоступность не превращается
в подставной reader-close PASS. Сам факт вызова cancel не является доказательством.

#### Фактические локальные проверки нового теста

| Проверка | Результат |
|---|---|
| `b8_cancel_test.py` | **PASS**, 7 tests: barrier/event order, headers/auth forwarding, ранний EOF, timeout, reader EOF до cancel, настоящее Linux inode close/fd release, защита от старого close event |
| `b8_metrics_test.py` | **PASS**, 12 tests; существующие fail-closed metrics guards сохранены |
| Targeted Go race: native cancellation и B1 buffered slow client/final fragment | **PASS**, downloads 1.022s / httpx 1.344s package times; net.Pipe, не Chromium |
| Python syntax + E2E discovery | **PASS**, existing runner обнаруживает все **6** E2E tests |
| `git diff --check` | **PASS** |
| Новый Chromium cancellation E2E | **SKIP локально / INCOMPLETE на хосте**, прежние sandbox Docker/TCP/Chromium restrictions; не обходились и повторно не пробовались |
| Full Go/JS/PostgreSQL/browser reruns | **SKIP**, ранее подтверждены на хосте; production-код этим тестом не менялся |

Локальные cancellation regressions используют controlled I/O и настоящий
inotify на **своём Python-owned temporary file**; они не выдаются за Go/Chromium
E2E PASS. Для Go storage inode фактическое доказательство появится только после
следующего хостового запуска:

```bash
cd /home/yaretsuo/gocloudengine
env -u GCE_TEST_BINARY GOMAXPROCS=2 GOFLAGS='-mod=readonly -p=2' CHROMIUM_PATH=/usr/bin/chromium .venv/bin/python test/acceptance/b7_e2e.py RealBackend.test_native_download_cancel_closes_go_reader
```

`GCE_B82_DOWNLOAD_MIB` на этот test не влияет: source всегда sparse 1 GiB, через
proxy проходит только 64 KiB. Harness создаёт и удаляет только своё окружение,
не использует production data/volumes/secrets. Для повторения полного suite после
targeted PASS — та же команда без `RealBackend.test_native_download_cancel_closes_go_reader`.
Новые файлы: `b8_cancel.py`, `b8_cancel_test.py`; изменены `b7_e2e.py` и этот документ.
SQL migrations, Go production files, browser production assets и workflows не
менялись в рамках добавления cancellation test. Commit/push/merge/release нет.

### История хостовых ошибок Chromium profile/CDP (устранены)

Последние результаты **сообщены пользователем с Arch Linux**, не повторялись в
песочнице: PostgreSQL 16 integration **PASS**, PostgreSQL 17 integration **PASS**,
B5 Chromium **16/16 PASS**. Real backend E2E — **4/5 PASS**, native large download
**FAIL до измерений**: `StopIteration` в поиске `--user-data-dir=`. Это отказ
измерительного harness, а не подтверждённый auth/download/PDF defect. На этом этапе
исправленный harness ещё ожидал повторного запуска; позднее получен Host PASS выше.

**Повторная хостовая проверка после первого исправления:** browser-level CDP
вернул `Command line not returned because --enable-automation not set`. Остальные
четыре E2E, PostgreSQL 16/17 и B5 Chromium остаются подтверждёнными пользователем;
результат нового native test пока **ERROR / измерения не начались**.

Причина второго отказа установлена по **реально установленному Playwright
1.64.1**: в `driver/package/lib/coreBundle.js` массив `chromiumSwitches()` не
содержит `--enable-automation`; `_innerDefaultArgs()` дописывает headless/proxy и
пользовательские `args`, а `defaultArgs()` — user-data-dir/debugging pipe, но не
этот флаг. Прежний `b7_e2e.py` передавал только headless/downloads/executable_path.
Таким образом, предположение предыдущего исправления о default automation flag
было неверным. Bundled `types/protocol.d.ts` явно требует этот flag для
`Browser.getBrowserCommandLine`; сообщение реального Chromium подтверждает guard.
Версии Playwright/Chromium, системный wrapper и production-код не менялись.

Минимальное исправление: `launch_metrics_chromium` явно передаёт
`args=["--enable-automation"]` при запуске **только изолированного E2E browser**.
`b7_e2e.py` использует этот helper, сохраняя headless, downloads_path и опциональный
CHROMIUM_PATH. Две новые socket-free regressions моделируют точное ограничение
CDP: без флага identity query отклоняется и session отсоединяется; запуск через
helper передаёт flag и позволяет query для default и system Chromium path.
Это unittest с CDP stub, **не доказательство запуска реального Chromium**.
RSS, фактический PID, profile validation и fail-closed sampler не ослаблены.
Тогда повторный запуск ожидался; теперь оба native size cases подтверждены Host PASS выше.

Причина: предположение, что `/proc/<browser-pid>/cmdline` содержит исходный argv
с NUL-разделителями. На Linux Chromium `SetProcessTitleFromCommandLine` соединяет
аргументы пробелами, а `setproctitle` переписывает argv memory. Поэтому даже для
правильного browser PID после `split(b"\0")` может остаться одна длинная строка,
не начинающаяся с `--user-data-dir=`. Это подтверждается
[upstream Chromium source](https://chromium.googlesource.com/chromium/src/base/+/main/process/set_process_title.cc)
и воспроизводится socket-free regression, включая profile path с пробелами.
Исходный `/proc` dump с хоста не предоставлен, поэтому отдельно не заявляется,
что проверены точные bytes его process title или исключены все особенности
его launcher. Из traceback нельзя заключить, что PID был неправильным.

Исправление ограничено test harness:

- Через **то же browser-level CDP connection** выбирается ровно одна запись
  `SystemInfo.getProcessInfo` с `type=browser`; PID проверяется как положительное
  целое. Порядок browser/renderer/GPU records не влияет на результат. При нуле
  или нескольких browser records — явная ошибка, без выбора первого PID.
- Profile берётся из структурированного `Browser.getBrowserCommandLine.arguments`,
  без `/proc/cmdline`, `shlex`, поиска других Chromium processes или guessed path.
  E2E launcher теперь **явно** передаёт `--enable-automation`, необходимый для
  этого CDP метода; на defaults не полагаемся. Отказ метода не скрывается fallback-ом.
- Путь должен быть единственным, непустым, абсолютным, доступным, существующим
  непустым directory и не filesystem root. Поддержаны `--user-data-dir=PATH` и
  отдельный value; argv сохраняет пробелы внутри path. Missing/duplicate argument
  или недоступный profile дают RuntimeError, а не пустую disk metric.
- RSS обязан быть **положительным в baseline, каждом sample и final sample**.
  Нулевой RSS после старта больше не подменяется предыдущим положительным peak.
  Ошибка sampler завершает test с incomplete measurements; запись успешного JSON
  после такого отказа не выполняется. Все CDP sessions отсоединяются в finally.

Изменены `test/acceptance/b8_metrics.py`, `test/acceptance/b8_metrics_test.py`,
launcher в `test/acceptance/b7_e2e.py` и этот документ. Production
auth/download/upload/PDF, Docker/Go/security settings не менялись
в рамках этих исправлений harness. Новый unittest автоматически попадает в имеющийся
CI discovery `-s test/acceptance -p '*_test.py'`, без нового workflow.

| Проверка этого исправления | Результат |
|---|---|
| `.venv/bin/python -m unittest discover -s test/acceptance -p b8_metrics_test.py -v` | **PASS**, 12 tests, ~0.01s; реальные Chromium/RSS этим не подтверждаются |
| Python syntax: metrics, metrics tests, b7_e2e | **PASS** |
| `git diff --check` | **PASS** |
| Native Chromium E2E / реальные измерения после fix | **PASS на хосте позднее** (64 MiB, 1 GiB, полный suite 5/5); **SKIP локально**, sandbox restrictions |
| Go/Docker/PostgreSQL/JS reruns | **SKIP**, не затронуты этим Python-only fix; ранее подтверждённые результаты сохранены |

Повторить **только native test**, с текущей рабочей копией и свежей сборкой backend:

```bash
cd /home/yaretsuo/gocloudengine
set -euo pipefail
rm -f artifacts/b82/native-download-metrics.json
env -u GCE_TEST_BINARY GOMAXPROCS=2 GOFLAGS='-mod=readonly -p=2' GCE_B82_DOWNLOAD_MIB=64 CHROMIUM_PATH=/usr/bin/chromium .venv/bin/python test/acceptance/b7_e2e.py RealBackend.test_large_native_download_without_javascript_blob
cat artifacts/b82/native-download-metrics.json
```

В команде явно выбран payload **64 MiB**, независимо от inherited environment;
для отдельного 1 GiB profile заменить значение на `GCE_B82_DOWNLOAD_MIB=1024`. Harness создаёт собственные PG17 tmpfs,
storage, аккаунт и Chromium profile и удаляет только их. Отсутствие JSON после
ошибки — не успешные измерения. B8 не завершён; **READY FOR HOST VALIDATION**.

### Архитектура и security invariants

**Native download.** Новый authenticated `POST /api/v1/files/{id}/download-ticket`
возвращает relative same-origin URL `/dl/{id}/{ticket}`. UI создаёт attachment
anchor непосредственно на него; download не вызывает `Response.blob()`,
`arrayBuffer()` или object URL. Обычные access/refresh credentials остаются только
в существующем auth transport; JWT/refresh никогда не помещаются в download URL.
Существующий Bearer content API сохранён; явно добавлен его HEAD route.

- Ticket — 32 bytes `crypto/rand` (256 bits), base64url без padding. В памяти
  сервера сохраняется только SHA-256, неизменяемые file/owner и непрозрачный
  server-only session snapshot. Snapshot содержит проверенные claims, **не signed
  JWT/refresh**; снаружи auth его нельзя сконструировать с произвольными claims.
- Срок начала: **min(60s, исходный access JWT expiry)**, без JWT clock-skew leeway.
  Expiry исключительная. Это может быть существенно меньше 60s. Новая выдача
  после 401 использует прежний B4 refresh coordinator, а не обход проверки.
- Cache ограничен **1024 globally / 8 per owner на процесс**, mutex защищает
  admission, expiry heap и consume. Очистка по heap при issuance; неиспользованные
  expired entries могут оставаться до следующего issuance, но общий размер bounded.
  Переполнение — 429 `download_busy`, без eviction ещё действующих tickets.
- Первый GET **атомарно расходует** ticket перед DB/file validation, даже если
  проверка/Range/передача впоследствии завершится ошибкой. Повторный GET — 404.
  HEAD повторно проверяет доступ, но не расходует ticket. GET Range поддерживается;
  автоматический resume/multiple Range GET с тем же ticket **не поддерживается**.
  После обрыва нужен новый authorized ticket; нет blind retries.
- Перед выдачей проверяются активная owner-owned запись файла и живая B4 session.
  Перед каждой redemption снова проверяются family, security version, MFA,
  сроки session/access и owner/active file. Из `VerifyAccess` извлечён общий
  private helper; SQL и прежняя auth семантика не изменены. DB недоступна или
  session отозвана — stream не начинается. Delete и смена security version
  закрывают **новые** redemption, без автоматического Force/recovery.
- Ticket — **bearer capability**, а не второй логин: другая учётная запись не
  может получить ticket чужого файла или подставить свой file ID. Укравший сам
  ticket может использовать его scope до consume/expiry. Не заявляется привязка
  предъявителя к браузеру или защита уже утёкшего bearer от использования.
- JSON и content/error responses ticket routes: `Cache-Control: no-store`,
  `Referrer-Policy: no-referrer`; anchor `rel=noreferrer`. Ticket не сохраняется
  в localStorage/analytics. Текущий request logger пишет Chi route patterns,
  HAProxy log-format — status/bytes/duration, без URL. Тест проверяет отсутствие
  capability, access и query secret в app logs. Внешние ingress/APM не должны
  записывать URL `/dl/*`; browser download history/локальный профиль остаются
  чувствительными, как для любой capability.

**Почему без таблицы из исходного плана.** Единственный текущий production app
позволяет избежать migration и нового shared-state протокола. Cache принадлежит
router/process: restart, выдача в одном instance и redemption в другом дают
безопасный 404, без восстановления доступа. **Нет distributed admission/consume
гарантии или поддержки round-robin replicas.** Для replicas нужен shared store
с атомарным consume либо проверенная routing affinity; это deployment limitation.
Отдельного COMMIT выдачи ticket нет, поэтому неизвестный DB COMMIT не превращается
в разрешение выдачи. Upload COMMIT resolution A02 не меняется.

**Transfer lifetime/cancellation.** После validation управление получает прежний
`files.Handler.Download`/`ServeDownload`: seekable reader закрывается handler-ом,
Content-Disposition с Unicode filename, MIME, GET/HEAD/Range, B1 hard/idle deadlines
сохраняются. Короткий DB context заканчивается **до** передачи и не передаётся
storage reader. Client disconnect освобождает stream; unit regression проверяет
это реальным net/http через net.Pipe, с 64 MiB generated reader и событием cleanup.
Это не TCP/Chromium E2E. Уже принятый native stream управляется браузером: отмена
через browser download UI; logout не может отозвать уже переданные bytes и не
прерывает автоматически уже авторизованный native stream. Новые redemption
проверяют logout. Pending issuance/preview/upload отменяются при logout/account
switch, поздняя выдача не кликает anchor после смены epoch.

**Preview.** Images: admission **16 MiB**, PDF: **32 MiB**, file size должен быть
positive safe integer. Фактический response stream bounded, проверяется также
Content-Length; превышение отменяет reader, lock всегда освобождается. Изображения
получают только capped Blob; decode проверяет **16M pixels**, object URL очищается
при close/replacement. Проверка image dimensions происходит **после browser
image decode**: byte cap не ограничивает декодированную память, SVG/decompression
и сложность декодера. Это оставшийся риск, не гарантия RAM <=16 MiB.

PDF.js **6.5.438** получает `PDFDataRangeTransport`, initial chunk **64 KiB**,
один активный диапазонный поток, очередь максимум **16**, coalesced request
максимум **32 MiB** (не больше admitted file size), HTTP subrequests максимум **64 KiB**. Каждая передача проверяет
точный 206, Content-Range (включая total size), фактическую длину bytes. 416,
unexpected 200/no Range, truncated response и network failure завершают preview;
нет fallback на полное неограниченное скачивание. Один coalesced request получает
один `onDataRange`: PDF.js 6 закрывает range reader после этого callback.
Один active coalesced buffer ограничен 32 MiB, очередь хранит только пары offset,
а не 16 buffers такого размера. Это bound транспортного buffer, **не всего RAM**.
Порог 1 MiB отвергал валидные большие image/content streams: regression с
настоящим PDF.js и 2 MiB stream воспроизвёл timeout 10s на старом пороге и прошёл
после изменения. Тест явно проверяет logical range >1 MiB и HTTP reads <=64 KiB.
Cancel не ждёт завершения module/document/page/render promise: AbortSignal
завершает ожидание, task уничтожается, поздний worker ответ не возвращает viewer.
При первой page/render ошибке task также уничтожается, даже если signal не aborted.
Это не обещание мгновенного прерывания синхронной работы JS/декодера браузера.
`disableAutoFetch/disableStream`, B4 refresh/epoch guard, close/abort/destroy,
CSP, локальный worker, `isEvalSupported:false` и `useWasm:false` сохранены.
Перед canvas allocation проверяется максимум **16M pixels**. PDF.js caches,
worker/parser/decoded objects не имеют доказанного общего RAM/CPU bound: ranges
не означают, что весь маленький PDF никогда не будет прочитан при навигации.

**Multipart.** `fetchWithAuth` больше не создаёт `Request.clone()`/tee. Каждый
upload attempt строит **новую FormData из исходного File**, с новым boundary;
folder и session epoch фиксируются на batch. Переданный обычный FormData также
пересоздаётся из snapshot entries. Произвольный уже потреблённый Request/stream
не replay-ится. Допускается ровно один retry после **401** прежней session epoch,
через неизменённый B4 refresh. На сервере RequireAuth стоит перед upload handler/
admission/body parsing. Network error, timeout, 5xx/неопределённый upload outcome
**не повторяют POST автоматически**; A02 reconciliation и B3 budgets сохранены.
Один batch за раз; кнопка Stop upload использует AbortController. Отмена ожидания
refresh не отменяет уже начатую token rotation, но запрещает повтор multipart;
late refresh после logout/account switch не отправляет файл за другого владельца.
После отмены UI предупреждает о возможном pending result: нельзя трактовать
отмену как доказательство rollback. Одного отсутствия файла в listing недостаточно
для подтверждения исхода ещё завершающейся операции. Автоматического retry нет;
новая ручная отправка остаётся новым non-idempotent запросом и может создать
дубликат, если предыдущая операция позднее committed. Полноценного
resumable/idempotency browser protocol не добавлено. Browser File/FormData сами
по себе не доказывают constant memory на всех UA; 1 GiB default/1 TiB supported
server max upload не изменены.

### Тесты и CI

- `internal/downloads/downloads_test.go`: HEAD/Range/replay, invalid/file scope,
  foreign owner issuance, expiry/revocation/delete, отсутствие secrets в logs,
  owner/global capacity, heap expiry, deadline <=access expiry, 30 concurrent GET
  consume с channel barrier и один победитель; cancellation и cleanup stream.
- `internal/auth/download_test.go`: запрет grants без live DB validation,
  zero/invalid snapshot и отменённый context. SQL semantics дополнительно покрывает
  новый tagged `TestB8NativeDownloadOwnerFamilyAndFileRevocation` на настоящей БД:
  other owner, HEAD/GET/Unicode attachment, consume, logout/factor change/delete.
- `test/acceptance/b8_test.cjs`: 10 deterministic shipped-app VM tests — native
  anchor/no Blob/JWT URL, late logout, foreign URL, multipart 401 refresh с теми же
  file bytes и свежим body, неизвестный outcome без retry, cancellation/account
  switch, preview overflow/cancel и строгие PDF 206/416/no Range/truncation.
- `pdf_test.mjs`: 11 tests, включая настоящий vendored parser/worker с PDF больше
  initial chunk, 2 MiB content stream, cancel при pending worker и oversized canvas
  до allocation с немедленным task cleanup; это **не browser rendering**.
  Сохранён весь lifecycle suite. Существующие 9 session JS regressions проходят.
- CI browser job запускает B8/PDF JS tests через Node из **pinned Playwright**
  package (локально v24.22.1), без отдельного Node/runtime dependency. Существующие
  B4/B5 Chromium fixtures и B7 real backend E2E остаются включены.
- В `b7_e2e.py` добавлен настоящий backend test
  `RealBackend.test_large_native_download_without_javascript_blob`: отдельные
  PG17/tmpfs, аккаунт, storage и Chromium profile; seed валидной isolated metadata
  и sparse blob, default **64 MiB**, configurable **16..1024 MiB**; реальный HTTP,
  native download, запрет Response.blob, bytes/SHA-256/filename и replay 404.
  Seed не меняет 1 MiB upload limit этого harness и не является upload test.

### Воспроизводимые измерения (хостовый запуск PASS, численные артефакты здесь недоступны)

`b8_metrics.py` снимает baseline/peak aggregate browser+descendants RSS из Linux
/proc и logical bytes profile+downloads, 100ms sampling + final sample. Страница
снимает sampled JS heap (`performance.memory`, если доступно). Отдельно фиксируются
время от POST до download event и до download complete. RSS суммирует shared pages
несколько раз; sampling может пропустить короткий пик, logical bytes != allocated
blocks, JS heap != whole browser RAM. Backend sparse seed не входит в client disk
метрику. JSON не содержит URL/credentials и пишется только после успешного test:
`artifacts/b82/native-download-metrics.json`. Ошибка sampler или недоступный browser RSS запрещают выдачу успешных measurements;
проверены RSS/disk helpers и injected sampler failure без запуска браузера.
Старый файл следует удалить до нового
запуска, чтобы не принять stale artifact за свежий PASS.

Хост подтвердил успешные native E2E для 64 MiB и 1 GiB. Численные JSON этих
запусков сюда не переданы: не утверждаются величина улучшения относительно Blob,
конкретная пиковая память/disk overhead/timing. Native cancellation проверяет новый
automated test выше, который ещё требует host PASS; здесь не выдаётся net.Pipe
или Python-owned inode test за доказательство настоящего browser cleanup.

### Фактическая приёмка в песочнице

Работа продолжена **2026-11-10** из сохранённого дерева, без повторной реализации.
Review охватил все изменённые auth/ticket/routes, browser upload/download, PDF
transport/lifecycle, tests/metrics, CI и документацию. Исправлены только
подтверждённые проблемы PDF и достоверности измерений, без смены архитектуры.
Сохранённые Docker/Chromium preflight от предыдущего запуска повторно не
запускались: sandbox profile прежний, запрет sockets уже установлен.
Все тяжёлые группы выполнялись последовательно; `GOMAXPROCS=2`, `go test -p 2`.
Логи и `checks.json` — ignored `artifacts/b82/`.

| Проверка | Статус | Фактический результат / время |
|---|---|---|
| Unit auth/downloads/files/httpapi/web, count=1 | **PASS** | повторно после resume, 3.220s wall |
| Race auth/downloads/files/httpapi/web | **PASS** | повторно после resume, 8.027s wall |
| Ticket race regressions count=30 | **PASS** | 2.220s wall, включает новый exclusive access expiry case |
| B1 slow-client/final-fragment buffered regression, race | **PASS** | 1.721s, net.Pipe |
| Расширенная unit/race команда с httpx/cmd/app и HTTP/1/2 TCP tests | **SKIP — environment blocked** | Реальная команда exit 1: существующие tests не смогли `listen tcp`, `socket: operation not permitted`. Не PASS, тесты не отключались |
| Go vet affected packages, включая cmd/app/httpx | **PASS** | 0.364s |
| Tagged PostgreSQL suite compile + vet | **PASS** | compile 2.067s после resume, сохранённый vet 0.615s; **не выполнение SQL** |
| PostgreSQL test execution | **SKIP** | Docker socket: `permission denied ... unix:///var/run/docker.sock`; повторных попыток/обходов нет |
| B8/PDF/session shipped JS / real PDF.js parser | **PASS** | **30 tests** (10 B8 + 11 PDF + 9 session), exit 0, 0.415s wall; Node pinned Playwright v24.22.1 |
| B4 session JS regressions | **PASS** | 9 tests входят в итоговые 30; отдельный предыдущий запуск 0.114s |
| JS/Python syntax | **PASS** | app.js, b7_e2e.py, b8_metrics.py |
| Full lint baseline | **PASS** | 401 known, **0 new**, 1.166s; legacy lint exit 1, gate exit 0; baseline не менялся |
| First lint attempt | **FAIL, исправлен** | Новый первый auth source требовал package comment; добавлен настоящий package doc, без exclusion |
| actionlint ci.yml | **PASS** | 0.032s |
| Chromium launch / fixtures / real backend E2E | **SKIP — environment blocked** | launch exit 1, crashpad `setsockopt: Operation not permitted`, SIGTRAP. Не запускались повторно с обходом sandbox |
| Peak browser RAM/temp disk/time-to-save | **SKIP** | Chromium не стартует; численные результаты отсутствуют |
| Remote CI / full B1–B7 / security/Docker reruns | **SKIP** | вне локальной B8.2 проверки; не затронутые gates не ослаблены |
| git diff --check | **PASS** | проверяется после итоговой документации |

### Последовательная хостовая приёмка (Arch Linux)

Не использовать production DB/volumes или реальные sessions. Тестовый PG harness
сам создаёт isolated container, а E2E удаляет только свой container/tmpfs/tempdir.
Ничего не устанавливать глобально; использовать существующие .venv и tools.

```bash
cd /home/yaretsuo/gocloudengine
set -euo pipefail
export GOMAXPROCS=2
export GOFLAGS='-mod=readonly -p=2'
unset GOCLOUD_RECOVERY_CHILD B6_SQL_BASELINE GCE_TEST_BINARY
go test -mod=readonly -p 2 -race -count=1 -timeout=180s ./internal/auth ./internal/downloads ./internal/files ./internal/httpx ./internal/httpapi ./internal/web ./cmd/app
go vet -mod=readonly -p 2 ./internal/auth ./internal/downloads ./internal/files ./internal/httpx ./internal/httpapi ./internal/web ./cmd/app
python scripts/ci/lint.py
python scripts/ci/docker_guard.py
# Последовательно PG16 затем PG17; образ берётся из существующего lock.
for major in 16 17; do
  export GOCLOUD_TEST_POSTGRES_IMAGE="$(python -c 'import json,sys; print(json.load(open("scripts/ci/images.lock.json"))["postgres"+sys.argv[1]])' "$major")"
  go test -mod=readonly -p 2 -tags=integration -race -count=1 -timeout=180s -run '^TestB8NativeDownloadOwnerFamilyAndFileRevocation$' ./test/integration
done
NODE="$(.venv/bin/python -c 'from playwright._impl._driver import compute_driver_executable; print(compute_driver_executable()[0])')"
"$NODE" --test --test-isolation=none --test-concurrency=1 test/acceptance/session_test.cjs test/acceptance/b8_test.cjs test/acceptance/pdf_test.mjs
CHROMIUM_PATH=/usr/bin/chromium .venv/bin/python test/acceptance/b5_browser.py
rm -f artifacts/b82/native-download-metrics.json
CHROMIUM_PATH=/usr/bin/chromium .venv/bin/python test/acceptance/b7_e2e.py
# Отдельный large profile; не параллельно с race, Docker suite или другим Chromium.
rm -f artifacts/b82/native-download-metrics.json
GCE_B82_DOWNLOAD_MIB=1024 CHROMIUM_PATH=/usr/bin/chromium .venv/bin/python test/acceptance/b7_e2e.py RealBackend.test_large_native_download_without_javascript_blob
cat artifacts/b82/native-download-metrics.json
git diff --check
```

Если Docker guard или одна группа упала, не считать последующие результаты
подтверждением этой группы. Отдельно выполнить новый automated
`RealBackend.test_native_download_cancel_closes_go_reader` по команде выше; пока
он не прошёл на хосте, native cancellation остаётся INCOMPLETE, не browser PASS. Сопоставимый baseline старого Blob flow и browser
upload memory profile остаются отдельными невыполненными измерениями A18.

### Изменённые файлы и review

- `internal/auth/download.go`, `download_test.go`, `tokens.go` — opaque snapshot и
  общий live-session verifier.
- `internal/downloads/downloads.go`, `downloads_test.go` — bounded one-use cache,
  routes adapter и regressions.
- `internal/files/handlers.go`, `internal/httpapi/router.go` — admission, native
  routes, explicit content HEAD, no-store.
- `internal/web/static/js/app.js`, `internal/web/templates/index.html` — native
  anchor, bounded image/PDF ranges, fresh multipart и cancel button.
- `test/acceptance/b8_test.cjs`, `pdf_test.mjs`, `b7_e2e.py`, `b8_metrics.py`,
  `b8_metrics_test.py`, `b8_cancel.py`, `b8_cancel_test.py` — VM,
  real parser и backend E2E/measurement harness.
- `test/integration/b8_download_test.go` — real SQL revocation/owner regressions.
- `.github/workflows/ci.yml` — запуск новых JS tests в существующем browser job.
- `docs/B8_IMPLEMENTATION.md` — фактическое решение и acceptance, старый план ниже
  сохранён как исторический, без обещаний уже выполненных измерений.

Одна целевая self-review: auth snapshot не переносит JWT, DB errors fail closed,
consume race и expiry under lock, lifetime reader, epoch/cancel перед retry,
PDF.js callback semantics, отсутствие unbounded report/cache и secrets в logs.
Исправлены обнаруженные в ходе реализации defects тестового harness (storage
seed должен находиться в storage/objects; Node Request должен сам выставлять
новый multipart boundary; PDF.js coalesced range должен получать один callback)
и package comment lint. При resume проверен именно порог 32 MiB, исправлены
abortable waits для pending worker и cleanup при первой page/render ошибке.
Sampler errors теперь явно завершают measurements с ошибкой вместо stale/нулевых
успешных метрик; injected sampler failure проверен отдельно (**PASS**, не browser
measurement). Security gates/baseline не ослаблялись. Native resume,
replicas/shared state, decoded PDF/image memory, browser cancel и фактические
измерения остаются явно ограниченными/непроверенными. Commit/push/merge/release
не выполнялись. Итоговая diff-stat ниже учитывает также новые untracked source/test files.

### Итоговый размер изменений B8.2

`git diff --stat` (tracked): **9 files, +976/−129**.
Новые files (ещё не git-added): **10, +1601 lines**; всего **19 files, +2577/−129**.
Git index не менялся; tests/evidence/binaries не добавлялись в index.

## B8.1: A19 verification и подготовка A18

База: `main` после merge PR #1, **833241b**; ветка `b8-final-improvements`.
Дерево перед работой чистое. **READY FOR REVIEW для B8.1. B8 не завершён**:
На момент B8.1 A18 оставалась открытой до реализации и измерений B8.2. Общий аудит B1–B7,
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

## A18: поведение до B8.2 (анализ B8.1)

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

## Исходный план B8.2 из B8.1 (исторический)

Ни одна функция ниже в B8.1 не была реализована. Фактическое решение B8.2 и
отличия от этого предложения описаны выше.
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

## B8.2 — результаты хостовой приёмки (2026-11-10)

Окружение: Arch Linux, Chromium 156.0.8078.79, Docker 29.9.3.

| Проверка | Результат |
|---|---|
| PostgreSQL 16 и 17, tagged integration/race | PASS / PASS |
| B5 Chromium | PASS, 16/16 |
| B7/B8 Chromium real backend E2E | PASS, 6/6 |
| Native download 64 MiB | PASS |
| Native download 1 GiB | PASS |
| Native download cancel | PASS: TCP disconnect, Go reader closed, 0 open descriptors |
| Go race (7 packages), vet | PASS |
| JS/PDF/session regressions | PASS, 30/30 |
| Lint baseline | PASS, 401 known, 0 new |
| git diff --check | PASS |

Измерения Chromium, native download:
- 64 MiB: RSS прирост 6.28 MiB, скачивание 0.124 s, 3 samples.
- 1 GiB: RSS прирост 8.61 MiB, скачивание 1.689 s, 24 samples.
- RSS — сумма browser process tree, а не исключительно память файла.
- Sampling с интервалом 100 ms может пропустить краткие пики.
- Это наблюдаемые результаты локального sparse-file теста, не
  универсальная гарантия потребления памяти или производительности.

Chromium cancellation E2E подтвердил active transfer barrier,
browser TCP disconnect, закрытие Go reader и отсутствие открытых
дескрипторов после отмены. До отмены передано 65536 bytes.

Локальная хостовая приёмка B8.2: PASS.
GitHub CI, security audit, PR/merge и beta release ещё не выполнены.
