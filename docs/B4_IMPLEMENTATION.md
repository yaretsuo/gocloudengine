# B4 — Session & TOTP Security (A09 + A10)

В Beta 7 Final данные web-сессии перенесены в IndexedDB. Web Locks и эпоха аккаунта сохранены. Описание localStorage ниже относится к реализации B4 до миграции. [Изменения Beta 7 Final](BETA7_LARGE_FILES.md#transfers)

Дата проверки: 2026-11-07. База изменений: B3 `95da8c5`. Commit не создавался.

## Подтверждённые исходные дефекты

- `refreshPromise` действовал в одной вкладке, а два отдельных ключа localStorage
  разделялись всеми вкладками. Параллельные refresh повторно использовали один
  токен и вызывали предусмотренный сервером отзыв семейства.
- Поздний refresh мог записать токены после logout; запрос мог повториться с
  токеном уже другого аккаунта.
- Успешный TOTP не оставлял в БД отметки о принятом timestep. Один код можно было
  принять повторно, в том числе в разных процессах.
- Замена активного фактора требовала пароль, но не текущий TOTP. Включение фактора
  не отзывала прежние refresh-сессии; access JWT проверялся без состояния аккаунта.
- Rotation продлевала expiry без абсолютного предела семейства. Cleanup удалял
  строки по индивидуальному expiry, теряя used hash при живых потомках.
- Один `UPDATE ... WHERE family_id AND revoked_at IS NULL` не защищал от snapshot
  race: ожидающий UPDATE мог не увидеть вставленного конкурентной rotation потомка.
  Гипотеза подтверждена отрицательным контролем на настоящем PostgreSQL.

## A09: координация origin и состояние браузера

`static/js/session.js` содержит общий менеджер, `app.js` использует его при login,
401/retry и logout. Серверный JSON Bearer/refresh API сохранён.

1. Web Locks API предоставляет эксклюзивную блокировку `gce.session.v2` на origin.
   Login также берёт эту блокировку. BroadcastChannel, TTL lease и выбор лидера по
   сообщениям не используются как средство эксклюзивности.
2. После получения блокировки менеджер **снова** читает localStorage. Если другая
   вкладка уже обновила access в том же поколении, возвращает эту новую пару без
   сетевого refresh. Состояние пары — одна JSON-запись `gce.session.v2`.
3. Независимый ключ `gce.session.epoch` служит барьером инвалидирования. Каждая
   запись содержит своё поколение, каждый reader сверяет его с барьером. Logout
   немедленно меняет барьер, не ожидая Web Lock или сети. Поздняя запись со старым
   поколением не становится действующей даже при гонке между проверкой и setItem.
   Новый login создаёт новое поколение; ответы предыдущего аккаунта его не меняют.
4. Перед HTTP refresh под блокировкой записывается durable marker `refreshing`.
   Закрытие вкладки освобождает Web Lock, но оставляет marker. Следующий владелец
   требует повторный вход: он не повторяет potentially used refresh token.
5. Ожидание lock и HTTP имеют отдельные timeout 15 секунд. Timeout ожидания не
   расходует refresh; повторная попытка захватить lock безопасна. При сетевой
   ошибке, timeout HTTP или неверном ответе результат rotation неопределён:
   менеджер инвалидирует поколение и требует **новый login**, без retry старого
   refresh. Best-effort logout старого токена отзывает всё семейство.
6. Запрос сохраняет исходное поколение и access. Retry после 401 выполняется
   только для того же поколения, максимум один раз. Credentials другого аккаунта
   не подставляются в старый запрос. Multipart clone/retry сохранён.
7. `storage` event распространяет logout/смену аккаунта; открытый UI переходит на
   login. Новая пара читается из общей записи, токены в сообщения и logs не идут.
8. Без Web Locks (в том числе небезопасный HTTP origin) fresh login работает,
   автоматический refresh **отключён**: после expiry нужен повторный вход.
   Ошибка/timeout получения lock не разрешает обход блокировки. Недоступный
   localStorage также не разрешает небезопасный refresh.

Старые ключи `access_token`/`refresh_token` удаляются при загрузке менеджера.
Миграция требует повторного входа, бесшовного переноса старых пар нет.

## A10: атомарное потребление TOTP

- `users.otp_last_step` — последний успешно принятый **реальный** counter текущего
  активного секрета. Проверяется окно из предыдущего, текущего и следующего шага
  (30 секунд, 6 digits, SHA1 — существующие параметры сохранены).
- Если код совпал в нескольких шагах, выбирается старший. SQL принимает только
  `last IS NULL OR last < accepted_step`, одновременно сверяя активный секрет.
  Уже принятый шаг и все более ранние шаги больше не принимаются, даже при
  откате часов. Это общая PostgreSQL-гарантия для нескольких экземпляров.
- Login берёт `users FOR UPDATE`, потребляет шаг и создаёт refresh в **одной**
  транзакции. Ошибка создания токена откатывает и потребление. Неверный код не
  меняет счётчик. При неизвестном COMMIT нельзя считать код неиспользованным:
  повторный login может потребовать следующий код.
- Enrollment использует отдельный pending secret с TTL 10 минут. Начальная
  настройка требует пароль; замена активного фактора — пароль **и свежий код
  активного фактора**. Pending secret не принимается в login.
- Confirmation потребляет код pending secret, атомарно активирует его и записывает
  его шаг как `otp_last_step`. Этот enrollment-код нельзя сразу повторить в login.
  Для нового секрета начинается собственная последовательность шагов.
- Disable требует пароль и свежий текущий TOTP. Старую password-only сессию нельзя
  использовать как единственное доказательство для изменения 2FA.
- Пароль проверяется в существующем ограниченном Argon2 pool. После захвата owner
  lock хеш и security version перечитываются: параллельная смена факторов/пароля
  не позволяет выдать сессию на основании устаревшей проверки.

Pending ceremony сама по себе не меняет активный фактор и не отзывает сессии.
После истечения её TTL настройку нужно начать заново. Отдельного recovery-code
или password-reset механизма B4 не добавляет.

## Отзыв сессий и token families

JWT содержит `sv` (security version), `mfa` и `sid` (family UUID). Каждый защищённый
HTTP-запрос проверяет в PostgreSQL актуальную версию, уровень фактора и наличие
действующего refresh-потомка этого семейства. Проверка имеет timeout 3 секунды,
ошибка БД закрывает доступ. Кеша отзыва нет. Production router всегда связывает
issuer с DB. Непривязанные JWT из низкоуровневого signature-test helper `Issue`
и прежние JWT без новых claims production authorization не принимает.

Триггер `users_security_change` при реальной смене `otp_secret` или password hash
увеличивает `security_version`, очищает pending ceremony и отзывает все refresh
пользователя. Он работает в транзакции изменения. Enable, replace, disable и
будущая смена пароля тем самым инвалидируют **и старые access, и refresh**.
Уже прошедшие авторизацию запросы не прерываются ретроактивно. Последующие проверки
и чувствительные auth-операции используют новое состояние.

После enable/replace/disable текущий UI явно завершает сессию и предлагает новый
вход. После enrollment нужно дождаться **следующего** кода. Нельзя использовать
один код для login и следующего чувствительного действия; при принятом будущем
skew-step может потребоваться подождать дольше одного обычного периода.

Все auth mutations берут общий owner lock до refresh row lock. Auth-транзакции
явно выбирают READ COMMITTED независимо от default isolation роли. RevokeFamily
сначала получает owner, затем отдельным SQL UPDATE читает свежий snapshot:
rotation и reuse сериализованы, новый потомок не ускользает. Logout отзывает всё
семейство даже по уже использованному токену, поэтому безопасен при refresh race.
Прямой вызов PostgreSQL RevokeFamily вне service сам открывает такую транзакцию.

`REFRESH_FAMILY_MAX_AGE` по умолчанию `720h` (30 суток), допустим `>0` и `<=8760h`
(365 суток). Непарсящиеся и переполняющиеся duration отклоняются при старте.
Срок фиксируется при login; rotation наследует `family_expires_at`, ограничивает
им refresh expiry и access expiry. Увеличение настройки влияет на новые семейства,
а не продлевает уже выданные. Значение может быть меньше refresh TTL.

Cleanup удаляет **все** строки семейства только после абсолютного deadline,
ограничивая переданный cutoff текущими часами PostgreSQL. Индивидуально истёкший
used hash сохраняется до этого момента. Его reuse отзывает всех живых потомков,
в том числе после нескольких rotation. Нужны синхронизированные часы экземпляров;
DB дополнительно не допускает создания токена после family deadline и не
авторизует истёкшее семейство. Индексы expiry и live-family обслуживают cleanup
и проверку каждого запроса.

## TOTP encryption и refresh transport

Оба дополнительных риска подтверждены, но **не устранены** в этом пакете:

- Активный и pending TOTP secret остаются plaintext в PostgreSQL и dump. Компромисс
  DB/backup позволяет клонировать второй фактор. Шифрование тем же JWT_SECRET или
  встроенным default key не добавлялось. Отдельное решение: AEAD envelope с key ID,
  отдельный KMS/secret-file keyring, поэтапное чтение legacy и шифрование при записи,
  проверяемая миграция, ротация с сохранением старых decryption keys и отдельная
  процедура восстановления keyring. До этого DB и backup требуют защиты от чтения.
- Web refresh остаётся доступным JavaScript в localStorage. Same-origin XSS может
  прочитать обе пары и обойти клиентскую координацию. CSP и отсутствие token logs
  не устраняют этот риск. Отдельное решение: browser-only HttpOnly/Secure cookie,
  SameSite/Path, полноценная CSRF-защита для login/refresh/logout/мутаций, проверка
  Origin и TLS proxy, миграция сессий; JSON transport оставить CLI/API. Частичного
  перехода на cookies нет, cookie-auth и новая CSRF-поверхность не добавлены.

## Миграция и развёртывание

`000011_session_security.up/down.sql`:

- users: `security_version bigint NOT NULL DEFAULT 1 CHECK >0`, nullable
  `otp_last_step CHECK >=0`, `otp_pending_until`;
- refresh_tokens: security version, MFA flag, absolute family expiry;
- индексы family expiry и live `(user_id,family_id)`; trigger revocation;
- legacy refresh **все отзываются**, active TOTP secrets сохраняются, старые pending
  ceremony очищаются. Последний ранее принятый шаг неизвестен: после миграции
  первый валидный login потребляет шаг по новой схеме.

Порядок: согласованный backup по B2; остановить все старые app/worker экземпляры;
применить migration ролью migration; восстановить grants штатной B2 процедурой;
развернуть B4, проверить `/readyz`, открыть ingress; перезагрузить старые вкладки
и повторно войти. Не делать rolling mix старых/новых binaries: старый код не
соблюдает новые инварианты. Старые авторизованные вкладки принудительно теряют
серверную сессию; UI нового поколения не мигрирует токены из legacy keys.

Readiness теперь требует чистую schema 11. Backup guard обновлён с 10 до 11,
чтобы B2 backup продолжал включать journal/reservations и новую auth-схему.
Это изменения совместимости, upload protocol и backup format не менялись.
Production Compose передаёт новый параметр; обязательных новых секретов нет.
Dev Compose сохраняет порты/volumes и поддерживает HTTP с описанным fallback.

Down предназначен для **offline rollback**: удаляет новые поля/trigger/indexes,
сохраняет active TOTP secrets, отзывает все refresh, не возвращает revoked сессии
и очищенный pending. Перед запуском старого binary **обязательно сменить JWT_SECRET**
для всего deployment: старый код не проверяет security version и иначе снова
примет ещё не истёкшие access JWT. После rollback нужен повторный вход. Возврат старого кода возвращает прежние
уязвимости; не использовать его как штатный production security rollback.

## Проверки

Среда: Arch Linux, Go 1.27.3, Docker 29.9.3, Compose 5.7.0, system Chromium.
Тесты запускаются с readonly go.mod; production данные, data/, существующие volumes
и пользовательские секреты не изменялись. Docker fixtures — Testcontainers либо
отдельные случайные Compose projects с временными volumes и тестовыми секретами.

| Проверка | Результат |
|---|---|
| `go test -mod=readonly ./...` | PASS |
| `go test -mod=readonly -race ./...` | PASS |
| `go vet -mod=readonly ./...` | PASS |
| `go test -mod=readonly -tags=integration ./test/integration ./cmd/app -count=1 -timeout=8m` (PG17) | PASS |
| `go test -mod=readonly -race -tags=integration ./test/integration -run 'TestB4\|TestOTP\|TestAuth' -count=1 -timeout=5m` (PG17 и PG16) | PASS |
| Snapshot race negative control и исправленный owner lock, включая default REPEATABLE READ | PASS |
| `/tmp/gce-b4-browser/bin/python test/acceptance/b4_browser.py` — 11 настоящих Chromium tests, две вкладки | PASS |
| `python3 -m unittest discover -s test/acceptance -p b2_test.py -v` — 11 tests | PASS |
| `docker build -t gocloudengine:b4-test-20261107 .` | PASS |
| `python3 test/acceptance/b2_smoke.py --version b4-test-20261107` | PASS |
| `python3 test/acceptance/compose_smoke.py --image gocloudengine:b4-test-20261107` | PASS |
| `git diff --check` | PASS |
| Единый browser E2E с настоящим Go/PostgreSQL backend через TLS ingress | SKIP — browser concurrency использует контролируемый HTTP fixture; настоящие auth API/SQL проверены отдельно |
| Firefox/Safari, mobile suspend и принудительное убийство browser process | SKIP — harness использует Chromium и закрытие отдельной вкладки |

SQL regression cases: параллельные login одного шага; rollback после потребления;
скошенные/старые шаги; параллельный enrollment; отзыв прежних access/refresh при
включении, замене и отключении; обязательная reauthentication; rollback и expiry
ceremony; fixed family lifetime; старый reuse после rotation/cleanup; concurrent
rotation/reuse и RevokeFamily/rotation; миграция legacy TOTP/сессий up/down/up;
logout через used token; действующие HTTP login/refresh/me/OTP endpoints.
Барьеры — удержанный owner lock, каналы перед COMMIT и наблюдение PostgreSQL
`pg_stat_activity`/wait_event; sleep не используется как доказательство порядка.

Browser tests используют **поставляемые session.js/app.js** и настоящий Web Locks,
общее localStorage и storage events двух страниц. Проверены два 401 после expiry,
один refresh, logout race, закрытие writer, network drop/timeout, безопасная новая
попытка через login, timeout lock и retry, смена аккаунта, late login, no-Web-Locks
fallback, настоящий небезопасный HTTP dev origin и переход UI на login. Fixture считает каждое применение refresh;
серверный reuse detection отдельно проверяется настоящими Go/PostgreSQL tests.
Для воспроизведения: отдельный Python venv, `pip install playwright`, системный
Chromium (`CHROMIUM_PATH` позволяет выбрать executable); download браузера не нужен.
Production smoke также подтвердил TLS-only ingress, XFF identity, DDL denial,
readiness при отказе БД и paired restore с blob SHA-256 на schema 11.

## Ограничения

- XSS/localStorage и plaintext TOTP at rest остаются явными отдельными решениями.
- Сеть, которая не доставила logout, не гарантирует удалённый отзыв: локальное
  поколение инвалидируется немедленно, серверный logout best effort. Старое
  семейство в любом случае ограничено absolute lifetime.
- Замороженная вкладка может удерживать Web Lock до resume/close. Остальные
  получают bounded timeout, но не крадут блокировку по таймеру. Это сознательная
  потеря доступности вместо повторного использования rotation token.
- Нельзя прервать уже авторизованную произвольную HTTP-операцию. Stateful проверки
  увеличивают зависимость auth от PostgreSQL и добавляют SELECT на запрос.
- Взаимоисключение browser refresh действует для сотрудничающего UI одного origin;
  сторонние API-клиенты обязаны координировать собственный refresh.
- Retention used hashes до family deadline увеличивает объём таблицы; lifetime
  ограничен, cleanup сохраняется, отдельная новая count quota сессий не вводилась.
- Нельзя восстановить сведения о TOTP replay до B4. После deployment старые
  сессии отзываются, активные secrets сохраняются, новые принятия уже атомарны.

Одна итоговая целевая самопроверка выполнена. Исправлены snapshot/epoch races,
привязка JWT к живому семейству, pin isolation и запрос проверки family по индексу.
Browser regression также подтвердил недоступность crypto.randomUUID на HTTP dev
origin; генерация epoch переведена на доступный там crypto.getRandomValues.
Посторонние A11–A20 не включены. Итог: **B4 IMPLEMENTED**.

## Изменённые файлы

- `.env.example`
- `cmd/app/serve.go`
- `cmd/app/serve_integration_test.go`
- `docker-compose.prod.yml`
- `internal/auth/handlers.go`
- `internal/auth/service.go`
- `internal/auth/service_test.go`
- `internal/auth/store.go`
- `internal/auth/tokens.go`
- `internal/auth/totp.go`
- `internal/config/config.go`
- `internal/httpapi/router.go`
- `internal/upload/readiness.go`
- `internal/users/store.go`
- `internal/users/user.go`
- `internal/web/handler_test.go`
- `internal/web/static/js/app.js`
- `internal/web/templates/index.html`
- `internal/web/templates/login.html`
- `internal/web/templates/setup.html`
- `scripts/backup.py`
- `test/integration/harness_test.go`
- `test/integration/migrate_lifecycle_test.go`
- `test/integration/otp_test.go`
- `test/integration/upload_benchmark_test.go`
- `test/integration/upload_http_crash_test.go`
- `test/integration/upload_operations_test.go`
- `test/integration/upload_restore_test.go`
- `docs/B4_IMPLEMENTATION.md`
- `internal/config/session_test.go`
- `internal/database/migrations/000011_session_security.down.sql`
- `internal/database/migrations/000011_session_security.up.sql`
- `internal/users/auth_store.go`
- `internal/web/static/js/session.js`
- `test/acceptance/b4_browser.py`
- `test/integration/b4_security_test.go`
