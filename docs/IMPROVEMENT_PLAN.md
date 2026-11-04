# Технический аудит GoCloudEngine и план улучшений

Дата: 2026-11-04. Проверенный commit: `5459900d9aa48752a12794d76c4a8eb9c8888520`.

Проект имеет понятную модульную структуру и существенный набор защитных механизмов. Главные препятствия для production — согласованность БД и объектов при сбоях, незавершённый протокол блокировок при изменении дерева, отсутствие общих ограничений ресурсов и недостаточная проверка SQL/жизненного цикла приложения. Подтверждённых P0 не обнаружено. Это не заключение об отсутствии уязвимостей.

## Область, метод и ограничения

Изучены `cmd/`, домены `internal/`, SQL-миграции, `test/integration/`, `go.mod`, Dockerfile, Compose, Makefile, CI, README и связанные части web UI. Анализ выполнен по исходникам и безопасным локальным проверкам. Секреты из `.env` и пользовательское хранилище `data/` не читались. Исходный код, зависимости и конфигурация не менялись; единственное изменение репозитория — этот документ.

Статусы выводов:

- **Дефект по коду**: поведение следует из реализации; динамическое воспроизведение отдельно оговаривается.
- **Риск**: опасное последствие зависит от сбоя, нагрузки или конфигурации; инцидент не доказан.
- **Улучшение**: технический долг или недостающий эксплуатационный механизм.

P1 — устранить перед публичным production; P2 — ближайший цикл надёжности; P3 — плановое улучшение. Сложность: S — до 1–2 инженерных дней, M — примерно 3–5 дней, L — неделя и более. Оценки включают тесты, но не ожидание инфраструктуры и ревью.

Не выполнялись Docker build/up, миграции, fsck, интеграционные тесты, нагрузочные атаки, установка инструментов или скачивание зависимостей. CVE-анализ и актуальность версий во внешних реестрах не проверялись: наличие/отсутствие известных уязвимостей из этого аудита не следует.

## Архитектура и зависимости

| Слой | Связи и оценка |
|---|---|
| `cmd/app` | Composition root вручную собирает DB, storage, сервисы, HTTP и janitor: [serve.go:63](../cmd/app/serve.go#L63). Это удобно для небольшого монолита. |
| `httpapi`, `httpx`, `web` | Router связывает доменные handlers; middleware вынесены отдельно. UI обращается к тому же API. `web.Handler` сохраняет зависимость от `auth.Service`, хотя страницы её уже не используют: [handler.go:32](../internal/web/handler.go#L32). |
| `auth`, `users`, `files`, `shares` | Основной поток handler → service → repository соблюдён. `auth` зависит от моделей users; shares получает files через узкий `FileReader`: [service.go:23](../internal/shares/service.go#L23). |
| `database` | Общие `Querier` и `Transactor` помогают задавать границы транзакций. Однако сервисные интерфейсы знают SQL-абстракцию, а package содержит также pgx и migrate: [tx.go:11](../internal/database/tx.go#L11). Это прагматичная, но не полностью изолированная доменная модель. |
| `storage`, `maintenance` | Blob backend отделён интерфейсом. Maintenance имеет отдельные SQL-запросы; `users.Profile` читает files, что является осознанной связью между схемами: [store.go:110](../internal/users/store.go#L110). |
| `apperr` | Единая схема ошибок удобна, но объявление «transport-agnostic» неточно: тип хранит HTTP status и импортирует `net/http`: [apperr.go:8](../internal/apperr/apperr.go#L8). |

Циклов импортов нет в успешно собранном графе обычных тестов. Микросервисы или массовая перестройка слоёв здесь не нужны. Приоритет — явно зафиксировать инварианты хранения, общий порядок блокировок и жизненный цикл ресурсов.

Что уже сделано хорошо:

- SQL параметризован; чтение/изменение пользовательских ресурсов фильтруется по владельцу. Share-токены и refresh-токены сохраняются в виде SHA-256, генерируются криптографически случайно.
- JWT проверяет алгоритм, issuer, audience, expiration и тип; пароли используют Argon2id с солью и ограничениями параметров PHC.
- TOTP активируется в два этапа; SQL compare-and-set защищает подтверждение от подмены pending-секрета: [users/store.go:90](../internal/users/store.go#L90).
- Финальная проверка квоты под `FOR UPDATE` учитывает trash; папочные операции используют блокировку владельца. Циклы дерева проверяются до перемещения.
- Local storage использует `os.Root`, валидацию ключей, staging и rename; ошибки SQL не раскрываются клиенту. Есть CSP, `nosniff`, request ID, readiness и soft delete.
- Docker multi-stage, distroless nonroot; `.env` исключён из build context; миграции запускаются отдельным сервисом до app.

## Приоритетный список

| ID | Приоритет | Сложность | Статус | Задача |
|---|---|---|---|---|
| A01 | P1 | M | Дефект по коду | Общая блокировка для move файла и удаления папки |
| A02 | P1 | L | Риск потери данных | Безопасный исход неопределённого COMMIT |
| A03 | P1 | M | Риск потери данных | Безопасный online fsck с удалением |
| A04 | P1 | L | Риск доступности | Ограничить staging, число объектов и тяжёлые запросы |
| A05 | P1 | M | Риск доступности | Ограничить время чтения/записи HTTP |
| A06 | P1 | S | Дефект по коду | Исключить capability-токены из error/panic logs |
| A07 | P1 | M | Риск конфигурации | Production-профиль TLS, DB roles, proxy trust |
| A08 | P2 | M | Дефект по коду | Дождаться janitor и завершить активные HTTP-запросы |
| A09 | P2 | M | Дефект по коду | Синхронизация refresh между вкладками |
| A10 | P2 | L | Риск безопасности | Укрепить жизненный цикл TOTP и сессий |
| A11 | P2 | M | Дефект по коду | Пагинация папок вместо отказа после 1000 |
| A12 | P2 | S | Дефект по коду | Ограничить частоту sweep rate limiter |
| A13 | P2 | M | Риск долговечности | Обработать fsync каталогов и cleanup failures |
| A14 | P2 | L | Улучшение | SQL/concurrency/HTTP/browser тесты в CI |
| A15 | P2 | M | Улучшение | Backup/restore, readiness, metrics и лимиты контейнера |
| A16 | P2 | M | Улучшение | Индексы и масштабирование maintenance |
| A17 | P2 | M | Дефект/улучшение | Deadlines, ошибки и владение ресурсами миграций |
| A18 | P2 | M | Улучшение | Большие файлы в браузере |
| A19 | P3 | S | Дефект по коду | Параметры TOTP и валидация конфигурации |
| A20 | P3 | M | Улучшение | Контракты пакетов, документация и воспроизводимость |

## P1 — до публичного production

### A01. Перемещение файла может оставить его в удалённой папке

**Основание:** [files/service.go:261](../internal/files/service.go#L261), [repository.go:188](../internal/files/repository.go#L188), [folder_service.go:151](../internal/files/folder_service.go#L151), [repository.go:291](../internal/files/repository.go#L291).

`Update` проверяет `FolderOwned`, затем делает `MoveFile`, но не вызывает `LockOwner`. Удаление дерева и папочные перемещения эту блокировку используют. Допустимый порядок: move проверяет живую папку → другая транзакция soft-delete этой папки завершается → move записывает `folder_id`. FK проверяет существование строки, а не `deleted_at`. Активный файл оказывается в недоступной через listing папке; существующая share-ссылка продолжает работать, поскольку проверяется только `files.deleted_at`. После hard-delete папки FK `ON DELETE SET NULL` может перенести такой файл в корень.

Это логическая гонка по коду, не Go data race; на PostgreSQL в аудите не воспроизводилась. **Исправление:** единый протокол `LockOwner → проверить папку → изменить файл` для операций, меняющих членство в дереве. **Приёмка:** тест на реальной БД с барьерами между проверкой и move; после удаления дерева активных файлов внутри него нет, share закрыта. Проверить также move из удаляемой папки.

### A02. Удаление blob после любого transaction error опасно при неопределённом COMMIT

**Основание:** [files/service.go:134](../internal/files/service.go#L134), [service.go:167](../internal/files/service.go#L167), [database/tx.go:51](../internal/database/tx.go#L51).

Blob публикуется до транзакции, а любая ошибка `WithTx`, включая `Commit`, вызывает удаление объекта. При потере соединения после фиксации на сервере ответ COMMIT может не дойти до клиента. Тогда метаданные уже существуют, а компенсация удаляет содержимое. Этот сбой не моделировался; подтверждено отсутствие различения результатов транзакции.

**Исправление:** явное состояние upload/идемпотентный operation ID, различение гарантированного rollback и неопределённого commit. Не удалять объект при неизвестном исходе; передать reconciliation, проверяющему устойчивое состояние БД. Простое «SELECT не нашёл — удалить» без синхронизации с ещё завершающейся транзакцией недостаточно. **Приёмка:** fault injection до COMMIT, после серверного COMMIT до ответа, при timeout; никогда не остаётся подтверждённая активная строка с удалённым blob.

### A03. fsck использует устаревающий снимок метаданных для удаления

**Основание:** [maintenance/fsck.go:109](../internal/maintenance/fsck.go#L109), [fsck.go:182](../internal/maintenance/fsck.go#L182), [fsck.go:207](../internal/maintenance/fsck.go#L207), [cmd/app/fsck.go:21](../cmd/app/fsck.go#L21).

`AllFiles` читается один раз; затем выполняются walk и полное хеширование. Перед удалением «сироты» БД повторно не проверяется. Файл, опубликованный после снимка и успешно зарегистрированный позже, остаётся неизвестным сканеру. При достаточно малом `--grace` (разрешён даже 0) либо длительном сканировании он может быть удалён. Default grace 1h и CLI timeout 30m существенно сужают обычное окно, поэтому потеря данных с настройками по умолчанию здесь не объявляется доказанной.

**Исправление:** вначале запретить destructive online scan без согласованного протокола с uploads; использовать offline maintenance либо состояния/leases объектов, повторную проверку и карантин. Cutoff фиксировать в начале прохода. **Приёмка:** тест с upload между снимком и walk/удалением, grace=0 и сдвигом часов; активный объект не удаляется.

### A04. Квота не ограничивает временное потребление ресурсов

**Основание:** [files/service.go:95](../internal/files/service.go#L95), [service.go:110](../internal/files/service.go#L110), [service.go:139](../internal/files/service.go#L139), [httpapi/router.go:68](../internal/httpapi/router.go#L68), [users/password.go:16](../internal/users/password.go#L16).

Параллельные uploads видят одинаковый свободный остаток и каждый пишет объект до захвата quota lock. Итоговая квота защищена, но staging и ещё не зарегистрированные blobs могут занять существенно больше неё. Нет лимита параллельных загрузок, суммарного staging и числа объектов; нулевые файлы допускаются даже при полной квоте ([service_test.go:442](../internal/files/service_test.go#L442)). Папки и shares тоже не имеют счётной квоты. Один аутентифицированный пользователь может расходовать inode/metadata без расхода байтовой квоты.

Login ограничен по IP, но глобального ограничения одновременно выполняемого Argon2 нет (64 MiB на проверку). Много источников или неверный proxy trust обходят общий ресурсный бюджет. Это риски DoS; нагрузочный предел не измерен.

**Исправление:** reservations с истечением срока, per-user/global concurrency limits, минимальный резерв свободного места, count quotas, ограниченная очередь password verification. Проверять отмену до тяжёлой работы; context сам Argon2 не прерывает. **Приёмка:** на изолированном стенде параллельные uploads/zero-byte uploads/login не превышают заданные disk/RAM/queue budgets; отказ предсказуемый, без повреждения уже принятых файлов.

### A05. Размер запроса ограничен, длительность чтения — нет

**Основание:** [cmd/app/serve.go:89](../cmd/app/serve.go#L89), [httpx/respond.go:60](../internal/httpx/respond.go#L60), [auth/handlers.go:32](../internal/auth/handlers.go#L32), [files/handlers.go:44](../internal/files/handlers.go#L44), [storage/local.go:251](../internal/storage/local.go#L251).

Есть `ReadHeaderTimeout` и `IdleTimeout`, но нет read deadline для body и write deadline для медленного download. JSON декодируется до установки handler context timeout. `ctxReader` проверяет отмену лишь перед `Read`, а уже заблокированный `Read` она не прерывает. Клиент, который держит соединение открытым, может долго удерживать goroutine/FD и staging. Ограничение числа байтов не является таймаутом.

**Исправление:** короткие deadlines для JSON, отдельная политика idle/progress deadlines для streaming через ResponseController и/или явно настроенный reverse proxy. Не задавать один короткий абсолютный WriteTimeout для всех больших файлов. **Приёмка:** безопасные тесты на loopback с медленным body/читателем; ресурсы освобождаются в пределах бюджета, нормальная длительная передача работает.

### A06. Ошибки публичных download записывают секретный URL в лог

**Основание:** [shares/handlers.go:99](../internal/shares/handlers.go#L99), [httpx/respond.go:48](../internal/httpx/respond.go#L48), [httpx/middleware.go:160](../internal/httpx/middleware.go#L160).

При 500 на `/s/{token}` `WriteError` пишет `r.URL.Path`, содержащий capability-токен; Recoverer тоже пишет путь. Обычный RequestLogger использует шаблон маршрута, но это не защищает error/panic logs. Доступ к журналам становится достаточным для чтения файла по ещё действующей ссылке после восстановления сервиса. Обработка ошибки и логирование пути подтверждены кодом; фактическая утечка журналов не проверялась.

**Исправление:** общий sanitization пути/route pattern во всех логах, включая fallback; не логировать токены и authorization headers. **Приёмка:** принудительный storage error и panic для известного тестового токена; секрет отсутствует в перехваченном журнале, request ID сохранён.

### A07. Compose представляет development-конфигурацию, а не безопасный публичный профиль

**Основание:** [docker-compose.yml:7](../docker-compose.yml#L7), [docker-compose.yml:54](../docker-compose.yml#L54), [docker-compose.yml:56](../docker-compose.yml#L56), [httpx/middleware.go:82](../internal/httpx/middleware.go#L82).

App опубликован на всех интерфейсах по HTTP; DB/app/migrate используют одну учётную запись, по умолчанию `postgres` с паролем `postgres`. Это широкие полномочия и небезопасные значения для production, хотя DB порт привязан к loopback. При `TRUST_PROXY=true` принимается первый валидный X-Forwarded-For от любого peer. Подмена IP возможна при прямой доступности app или proxy, который добавляет адрес к непроверенному входному заголовку. При default `false` этой проблемы доверия нет.

**Исправление:** отдельный production overlay с TLS ingress, закрытым прямым app портом, обязательными секретами, отдельными runtime/migration DB roles, allowlist адресов proxy и нормализацией forwarded headers. Подтвердить требования к TLS внутри DB-сети. **Приёмка:** прямой обход ingress невозможен; поддельный XFF не меняет rate-limit identity; runtime role не может выполнять DDL. Существующее реальное окружение и firewall не исследовались.

## P2 — надёжность, безопасность и эксплуатация

### A08. Завершение приложения не ждёт janitor

**Основание:** [cmd/app/serve.go:73](../cmd/app/serve.go#L73), [serve.go:101](../cmd/app/serve.go#L101), [serve.go:115](../cmd/app/serve.go#L115).

Нет join/done для janitor. При ошибке ListenAndServe deferred закрытие storage/DB происходит до самого раннего `defer stop()`. При сигнале отмена отправлена, но завершение worker не ожидается. При timeout `Shutdown` код возвращает ошибку без принудительного `Server.Close`; активные handlers могут ещё использовать закрываемые зависимости до выхода процесса. Это дефект координации, а не доказанная гонка памяти внутри `sql.DB`/`os.Root`.

**Сделать:** явный stop/join, порядок «прекратить приём → дождаться/отменить handlers и worker → закрыть зависимости», `Close` после исчерпания grace. **Приёмка:** тесты bind failure, SIGTERM во время upload/janitor и зависшего клиента; нет работы после закрытия storage и утечки goroutines. Согласовать Compose `stop_grace_period` с приложением.

### A09. Refresh синхронизирован только в одной вкладке

**Основание:** [web/static/js/app.js:25](../internal/web/static/js/app.js#L25), [app.js:84](../internal/web/static/js/app.js#L84), [app.js:123](../internal/web/static/js/app.js#L123), [auth/service.go:209](../internal/auth/service.go#L209).

localStorage общий, `refreshPromise` принадлежит отдельной вкладке. Две вкладки могут прочитать один refresh token, после чего второй запрос отзовёт семейство. Это следует из кода; browser E2E в аудите не запускался. **Сделать:** межвкладочная координация refresh и повторное чтение актуального токена после получения блокировки; учесть logout одновременно с refresh. **Приёмка:** две вкладки с истёкшим access token остаются авторизованы, реальное повторное использование старого refresh по-прежнему выявляется. Не отключать reuse detection ради обхода ошибки клиента.

### A10. Укрепить TOTP и жизненный цикл сессий

**Основание:** [auth/service.go:170](../internal/auth/service.go#L170), [service.go:266](../internal/auth/service.go#L266), [auth/store.go:105](../internal/auth/store.go#L105), [auth/totp.go:66](../internal/auth/totp.go#L66), [users/store.go:72](../internal/users/store.go#L72).

- Успешно принятый TOTP timestep не сохраняется: один код можно использовать повторно в разрешённом окне. Добавить атомарную защиту от replay с учётом нескольких экземпляров и раздельных login/enrollment сценариев.
- Включение/смена 2FA не отзывает старые refresh-сессии; access JWT не несёт authentication strength/session version. Ранее похищенная сессия может жить после включения фактора. Определить policy reauthentication, смены фактора и отзыва; это не password-only обход свежего login.
- Каждая ротация продлевает expiry, а janitor удаляет старые строки по их индивидуальному expiry. Старый уже удалённый token не позволяет найти живое семейство для reuse revocation. Ввести явную family lifetime/состояние и согласованную retention policy.
- TOTP secrets в БД открытые, refresh в браузере доступен JS через localStorage. Это усилители последствий компрометации БД/XSS, а не доказательство SQL injection/XSS. Рассмотреть шифрование TOTP с отдельным управлением ключами и HttpOnly/Secure cookie для web refresh; при cookie-переходе добавить CSRF-защиту.

**Приёмка:** replay одного timestep атомарно отклоняется; тест отзыва ранее созданной сессии при включении 2FA; family cleanup не нарушает документированную политику; отдельные тесты cookie/CSRF при изменении транспорта.

Дополнительная **гипотеза**, требующая PostgreSQL-теста: concurrent reuse старого токена и rotation текущего потомка могут взаимодействовать с statement snapshot `RevokeFamily` ([store.go:97](../internal/auth/store.go#L97)); блокировки только представленной строки недостаточно для доказательства атомарности всех операций семейства. Проверить барьерами и при необходимости сериализовать по family ID. Успешная эксплуатация здесь не утверждается.

### A11. После 1000 дочерних папок listing перестаёт работать

**Основание:** [files/folder_service.go:12](../internal/files/folder_service.go#L12), [folder_service.go:68](../internal/files/folder_service.go#L68), [repository.go:218](../internal/files/repository.go#L218).

Создание и перемещение не ограничивают число детей; listing при 1001 возвращает conflict вместо доступной страницы. Пользователь может сам попасть в состояние, где UI не показывает папки для исправления. **Сделать:** cursor pagination по стабильной паре `(lower(name), id)` либо согласованный лимит create/move под lock. **Приёмка:** 1001+ папок доступны страницами либо лишняя операция отклонена до изменения БД.

### A12. При заполнении rate limiter сканирует всю map на каждом запросе

**Основание:** [httpx/ratelimit.go:53](../internal/httpx/ratelimit.go#L53), [ratelimit.go:73](../internal/httpx/ratelimit.go#L73).

При `len(visitors) >= 10000` условие пропуска sweep не действует: O(10000) проход выполняется под общим mutex даже для существующего ключа. Новые ключи блокируются до освобождения места. Mutex защищает map корректно; проблема — задержки/CPU под нагрузкой, не обнаруженная data race. **Сделать:** ограничить sweep по времени/объёму независимо от capacity, определить admission/eviction policy; для нескольких app replicas определить общую политику лимитов. **Приёмка:** benchmark full map и параллельных Allow; стоимость запроса не зависит линейно от ёмкости на каждом вызове.

### A13. Долговечность записи и уборка объектов требуют уточнения

**Основание:** [storage/local.go:65](../internal/storage/local.go#L65), [local.go:85](../internal/storage/local.go#L85), [local.go:183](../internal/storage/local.go#L183), [maintenance/janitor.go:102](../internal/maintenance/janitor.go#L102).

`syncDir` после rename игнорируется, новые shard directories не имеют явно обработанной цепочки fsync родителей. Atomic rename не доказывает сохранность после power loss на любой FS. Crash до фиксации метаданных оставляет опубликованный orphan; janitor чистит expired rows и `.tmp`, но не опубликованные orphan blobs. README обещает больше ([README.md:173](../README.md#L173)). `CleanupTemp` ориентируется только на mtime, поэтому очень долго простаивающая активная загрузка может лишиться staging-файла.

**Сделать:** определить поддерживаемую FS/durability policy, обработать ошибки sync, внедрить безопасный reconciliation после A02/A03 и lease активных uploads либо гарантированный upload timeout короче temp TTL. **Приёмка:** ошибки sync не дают неподтверждённой гарантии сохранности; crash/restart тесты на отдельном стенде; активный staging защищён. Power-loss испытания в этом аудите не выполнялись.

### A14. Тесты не проверяют главные конкурентные инварианты

**Основание:** [files/service_test.go:352](../internal/files/service_test.go#L352), [auth/service_test.go:139](../internal/auth/service_test.go#L139), [maintenance/janitor_test.go:120](../internal/maintenance/janitor_test.go#L120), [web/handler_test.go:157](../internal/web/handler_test.go#L157), [.github/workflows/ci.yml:31](../.github/workflows/ci.yml#L31).

Fake transactors вызывают callback без настоящего rollback/commit/locks. Fake quota usage не вычисляется из PostgreSQL. Это подходящие unit doubles, но они не подтверждают SQL-конкурентность. Integration suite покрывает auth, OTP, quota и rate limit, однако не запускается в CI из-за build tag. Harness использует PostgreSQL 17 ([harness_test.go:52](../test/integration/harness_test.go#L52)), Compose — 16. Web-тесты в основном проверяют наличие HTML/JS строк, а не поведение браузера.

**Сделать:** CI job на поддерживаемой PostgreSQL major с integration tag; детерминированные барьеры вместо sleep для quota/move/delete/family concurrency; реальные rollback/commit failure тесты. Добавить HTTP multipart truncation/oversize/cancel, Range/HEAD, owner isolation для shares, janitor с реальными FK и fsck concurrency; browser E2E для refresh/2FA/preview. Unit-тесты CLI/config и lifecycle, fuzz для cursor/name/JSON/PHC. Не заменять смысловые проверки процентом покрытия. **Приёмка:** каждый P1 имеет regression test на соответствующей границе; SQL suite выполняется в CI.

### A15. Эксплуатационный профиль неполон

**Основание:** [Dockerfile:18](../Dockerfile#L18), [docker-compose.yml:43](../docker-compose.yml#L43), [cmd/app/healthcheck.go:31](../cmd/app/healthcheck.go#L31), [httpapi/router.go:112](../internal/httpapi/router.go#L112).

Healthcheck проверяет только `/healthz`, поэтому Docker healthy не означает доступность DB/storage; `/readyz` уже есть. Нет явных CPU/RAM/PID budgets, read-only rootfs, cap_drop и stop grace. Нельзя считать отсутствие настройки доказательством небезопасного runtime, но production-гарантий репозиторий не задаёт. Нет документированной процедуры согласованного восстановления PostgreSQL и blobs.

**Сделать:** использовать readiness при допуске трафика, оставить liveness отдельным; добавить ресурсные лимиты и hardening с writable `/data`; backup/restore двух хранилищ, RPO/RTO, ротацию ключей, recovery при dirty migration. Метрики: DB pool wait, in-flight transfers, disk/inode availability, orphan bytes, janitor last success/lag, latency/error rate. **Приёмка:** restore drill на отдельном окружении с fsck и проверкой скачивания; остановка укладывается в grace; сбой DB выводит узел из готовности. Сам по себе unhealthy в Compose не является политикой автоматического восстановления.

### A16. Maintenance и SQL требуют измерений на больших наборах

**Основание:** [maintenance/store.go:57](../internal/maintenance/store.go#L57), [fsck.go:114](../internal/maintenance/fsck.go#L114), [store.go:131](../internal/maintenance/store.go#L131), [janitor.go:191](../internal/maintenance/janitor.go#L191), [database/migrations/000002_refresh_tokens.up.sql:18](../internal/database/migrations/000002_refresh_tokens.up.sql#L18).

`fsck` держит весь список rows и две map объектов в памяти, затем читает все живые bytes для SHA-256. `CleanupTemp` читает весь каталог сразу. Quota SUM линейна по файлам владельца и повторяется до/внутри upload-транзакции, но полный quota index уже добавлен миграцией 000007 — его отсутствие не является дефектом.

Удаление folders ищет дочерние папки, включая deleted, тогда как индекс parent покрывает только active. Проверки FK и `SET NULL` тоже могут читать deleted files вне partial folder index. Refresh cleanup удаляет все expired rows, включая revoked, а expiry index частичный по `revoked_at IS NULL`. Возможные scan/lock задержки требуют EXPLAIN на данных; они не измерены.

Дополнительно: `purgeFolders` прекращает проход при числе удалённых leaf rows меньше batch; у цепочки папок это может быть один уровень за интервал. `purgeFiles` способен постоянно останавливаться на первых 100 неудаляемых объектах, не доходя до следующих. Это проверяемые ограничения прогресса.

**Сделать:** bounded batches/keyset scans, фиксированный cutoff, лимит памяти отчёта; EXPLAIN подходящих запросов и полные FK/cleanup indexes при подтверждении; проход папок до нулевого прогресса в рамках time budget; backoff/пропуск неудачных victims. Quota counter вводить только после профилирования с transactional инвариантом. **Приёмка:** план запроса и latency на репрезентативных данных, ограниченная память fsck, остальные victims очищаются при устойчивой ошибке одного batch.

### A17. Контексты, ошибки и ресурсы миграций

**Основание:** [users/handlers.go:25](../internal/users/handlers.go#L25), [database/migrate.go:39](../internal/database/migrate.go#L39), [cmd/app/migrate.go:21](../cmd/app/migrate.go#L21), [httpx/respond.go:41](../internal/httpx/respond.go#L41), [httpx/middleware.go:132](../internal/httpx/middleware.go#L132).

`/me` не имеет собственного deadline в отличие от большинства metadata handlers. Migration helpers проверяют ctx только на входе: пятиминутный CLI context не передаётся в `m.Up/Down/Steps`; statement timeout ограничивает отдельные операции, а не весь вызов. Migrator/source/driver не закрываются явно; при исправлении необходимо проверить владение переданным общим `sql.DB`, а не безусловно закрыть его из library helper.

Context cancellation/deadline и некоторые malformed multipart errors попадают в общий 500. RequestLogger читает `UserID` из контекста, созданного до RequireAuth: downstream `WithContext` не обновляет родительский request, поэтому поле user_id обычно отсутствует.

**Сделать:** единая политика metadata deadlines и error mapping; управляемая остановка миграций с явным ownership ресурсов; передача authenticated identity в access log через безопасное request-scoped состояние. **Приёмка:** тесты deadline, отмены запроса/миграции и наличия user_id; клиент не видит внутренние ошибки, отменённые запросы не засоряют 500 alerts. Утечка соединений в конкретном драйвере без измерения не утверждается.

### A18. Сервер стримит, web download сначала собирает полный Blob

**Основание:** [web/static/js/app.js:1204](../internal/web/static/js/app.js#L1204), [app.js:836](../internal/web/static/js/app.js#L836), [app.js:143](../internal/web/static/js/app.js#L143).

Download вызывает `res.blob()` до открытия ссылки сохранения; preview тоже загружает файл целиком. Это задерживает начало сохранения и требует клиентского временного хранилища; точное использование RAM зависит от браузера и не измерено. Каждый fetch клонирует request для retry, в том числе multipart: влияние tee/buffering больших uploads нужно профилировать.

**Сделать:** отдельный безопасный native download flow (например, краткоживущая capability с узкой областью), ограничение preview размера, range-based PDF loading; при replay uploads пересоздавать тело из исходного File при необходимости. Не передавать обычный access JWT в URL. **Приёмка:** browser-тесты крупных файлов, измерения peak memory/временного диска и времени до сохранения; отмена освобождает ресурсы.

## P3 — сопровождаемость

### A19. Небольшие дефекты контрактов

**Основание:** [auth/totp.go:37](../internal/auth/totp.go#L37), [totp.go:51](../internal/auth/totp.go#L51), [config/config.go:92](../internal/config/config.go#L92), [files/handlers.go:44](../internal/files/handlers.go#L44).

`NewTOTP(secret, period)` сохраняет period, но Generate/Validate всегда используют constant 30 секунд; поле digits тоже не управляет вычислением. Текущий production caller передаёт 30 секунд, поэтому сбой обычного входа не заявляется. Удалить неработающий параметр либо использовать его согласованно; проверить нестандартный период.

Config принимает любой положительный MaxUploadBytes без верхней границы: прибавления `+1` и `+multipartSlack` могут переполниться при экстремальной операторской настройке. PublicURL не проверяется как абсолютный допустимый URL. Добавить разумные границы размеров/TTL, URL validation и table tests. `--password-stdin` пример README с literal password всё равно сохраняет сам literal в истории shell ([README.md:91](../README.md#L91)); дать пример скрытого интерактивного ввода или чтения из защищённого источника.

### A20. Уточнить контракты, документацию и сборку

**Основание:** [storage/storage.go:26](../internal/storage/storage.go#L26), [files/handlers.go:139](../internal/files/handlers.go#L139), [README.md:168](../README.md#L168), [go.mod:3](../go.mod#L3), [Dockerfile:3](../Dockerfile#L3), [Makefile:50](../Makefile#L50), [web/static/vendor/README.md:8](../internal/web/static/vendor/README.md#L8).

`Storage.Open` требует `io.ReadSeekCloser`, а handlers отменяют metadata context до ServeContent. Для локального файла это работает, но будущий сетевой backend должен определить lifetime потока и реализацию seek/range; S3 нельзя обещать как тривиальную замену интерфейса. Выделить capability-интерфейсы для download и maintenance по мере реальной необходимости. Упростить неиспользуемую auth-зависимость web, актуализировать README (janitor не собирает published orphans, fsck не восстанавливает отсутствующие bytes) и DESIGN (UI указан как non-goal).

`go.mod` фиксирует Go 1.27.3, Docker builder использует плавающий `1.27-alpine`; базовые образы и actions заданы тегами. Это вопрос воспроизводимости, не доказательство недоступности версий. Большинство косвенных зависимостей добавляет testcontainers; они не означают, что все эти библиотеки включены в runtime executable. Не обновлять и не удалять зависимости без анализа реального import graph.

**Сделать:** согласовать toolchain, закрепить образы/actions с регулярным контролируемым обновлением, SBOM и vulnerability checks для Go, container и vendored JS; фиксировать инструмент сборки Tailwind и provenance/checksums browser assets. Запускать настроенный golangci-lint в CI после согласования версии. **Приёмка:** воспроизводимая release-процедура и smoke test итогового nonroot image в отдельном CI; документация описывает реальные возможности и ограничения.

## Результаты выполненных проверок

Все Go-команды выполнялись с `GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off`; тесты/vet дополнительно с `GOCACHE=/tmp/gocloudengine-audit-cache` и `-mod=readonly`. Использованы уже доступные toolchain и module cache. Отключение sumdb здесь служило офлайн-проверке и не предлагается для release pipeline.

| Проверка | Результат |
|---|---|
| `go version` | `go1.27.3-X:nodwarf5 linux/amd64` |
| `go test -mod=readonly -race -count=1 -timeout=120s -coverprofile=/tmp/gocloudengine-audit-coverage.out ./...` | Exit 0; все обычные тесты прошли, race reports нет |
| `go vet -mod=readonly ./...` | Exit 0, диагностик нет |
| Подсчёт statement coverage из профиля | 804 / 2153 = **37,3%** |
| `git diff --check` до и после записи отчёта | Exit 0; рабочее дерево исходно чистое; добавлен только этот документ |

Покрытие по пакетам в этом запуске: auth 46,5%; files 37,0%; httpapi 73,1%; httpx 46,4%; maintenance 54,0%; shares 30,3%; storage 73,8%; users 36,3%; web 75,0%; cmd/app, apperr, config, database — 0%. Это package-local coverage без `-coverpkg`, а не доказательство того, что функции вспомогательного пакета никогда не вызываются чужими тестами.

Race detector проверяет лишь исполненные Go-пути. Он не проверяет изоляцию SQL-транзакций, crash durability, браузерные гонки или несколько процессов. Интеграционные тесты исключены build tag, coverage не включает их выполнение. Container smoke test, EXPLAIN, security scan, restore drill и нагрузочные измерения остаются будущими работами, а не успешно пройденными проверками.

## Порядок выполнения и критерий готовности

1. Начать с A06 (маленькое исправление утечки в логах), A01 и необходимых integration regression tests из A14. Параллельно подготовить production-профиль A07 и HTTP limits A05.
2. Спроектировать единый протокол upload/reconciliation для A02/A03/A04/A13. Не добавлять автоматическое удаление orphan blobs до определения безопасных состояний и правил блокировки.
3. Закрыть lifecycle A08, session flow A09/A10 и эксплуатационный минимум A15. Провести контролируемые fault-injection и restore проверки в изолированном окружении.
4. По измерениям выполнить A11/A12/A16/A18, затем A17/A19/A20; включить необходимые проверки в CI.

Для публичного production: закрыты P1 либо есть проверенные компенсирующие меры; integration suite на поддерживаемой PostgreSQL выполняется в CI; восстановление метаданных и bytes проверено; известны budgets памяти/диска/соединений; shutdown и сбои COMMIT/reconciliation имеют воспроизводимые тесты. До этого утверждать production-ready по одному успешному `go test -race` оснований нет.
