# B2: production deployment и эксплуатация (A07 + A15)

B2 сохраняет T1/T2/T3, порядок `users → upload_operations`, бессрочные tombstones,
запрет destructive online fsck и возрастной уборки staging. SQL-миграции и upload
protocol не менялись. `docker-compose.yml` остаётся dev-профилем. Production —
**отдельный** `docker-compose.prod.yml`; объединять эти файлы через два `-f` нельзя:
Compose объединяет опубликованные порты, что вернуло бы обход ingress.

## Топология и запуск

Наружу опубликован только HTTPS `443 → proxy:8443`. HTTP-порт отсутствует.
HAProxy 3.2 завершает TLS (минимум TLS 1.2, HTTP/1.1 и HTTP/2), передаёт запросы
в `app:8080` через internal-сеть ingress. DB находится в другой internal-сети;
proxy к ней не подключён. App и DB не публикуют порты. Production app также
отклоняет обычные UI/API-запросы, пришедшие не от разрешённого TLS proxy, даже
если вызывающий может достучаться до private container IP. `/healthz`, `/readyz`
и внутренний `/metrics` остаются доступны операторам. Docker socket, host root
и администратор Docker считаются доверенной границей: они управляют сетями,
контейнерами, секретами и volumes. Не предоставлять доступ к Docker недоверенным
пользователям. Это single-host профиль, без HA и TLS внутри bridge-сети DB;
для multi-host/недоверенной сети нужны PostgreSQL TLS с verify-full и новая
сетевая политика, а не публикация 5432.

Подготовка на новом хосте:

```sh
python3 scripts/prod-secrets.py /srv/gocloudengine/secrets
docker volume create gocloudengine-prod-pgdata
docker volume create gocloudengine-prod-files
```

Создать `.env.prod` (не включать в Git):

```dotenv
VERSION=<проверенный-tag>
PUBLIC_BASE_URL=https://cloud.example.com
PROD_SECRETS_DIR=/srv/gocloudengine/secrets
TLS_PEM_FILE=/srv/gocloudengine/secrets/tls.pem
DB_ADMIN_USER=postgres
PGDATA_VOLUME=gocloudengine-prod-pgdata
FILES_VOLUME=gocloudengine-prod-files
UPLOAD_ROLLOUT_ENABLED=false
UPLOAD_JOURNAL_MAX_BYTES=<измеренный-бюджет-в-байтах>
```

`tls.pem` должен содержать действующую цепочку сертификатов и private key.
Сертификат получает/обновляет оператор или внешний ACME-процесс. Self-signed
сертификат используется только в изолированном smoke test. Нет fallback на
HTTP или default password. Скрипт создаёт случайные JWT/DB credentials один раз
и отказывается перезаписывать их. Директория секретов должна иметь mode 0700;
отдельные файлы — 0444 внутри защищённой директории: Compose file secrets
сохраняют host permissions, а `uid/gid/mode` не исправляют bind-mounted файл.
Это позволяет читать отдельные read-only mounts процессам UID 65532/70, не
делая host-директорию доступной другим пользователям. TLS PEM имеет ту же
политику. Включить секреты в отдельный зашифрованный off-host escrow.

```sh
docker compose --env-file .env.prod -f docker-compose.prod.yml config --quiet
docker compose --env-file .env.prod -f docker-compose.prod.yml build
docker compose --env-file .env.prod -f docker-compose.prod.yml up -d --wait
```

Не включать uploads только из-за нового Compose: gate A02 и измеренный journal
budget остаются обязательными, см. `A02_STAGE7.md`. Proxy использует 2-минутные
**inactivity** timeouts, не короткий total deadline, и не буферизует всё тело
перед writer. `UPLOAD_INGRESS_IDLE_TIMEOUT=2m`, hard limit отсутствует; application
hard/idle budgets A02/B1 сохраняются. Для других ingress или upload policies
нужна повторная проверка согласованности. `PROXY_IP` (default 172.30.80.2) и
`INGRESS_SUBNET` и `INGRESS_DYNAMIC_RANGE` можно изменить совместно при конфликте
подсетей. Static proxy IP должен лежать в subnet, но вне dynamic range: иначе
стартующий первым app может занять его адрес. App доверяет
только этому `/32`, не всей Docker-сети. `HTTPS_BIND`/`HTTPS_PORT` меняют только
адрес HTTPS-публикации; smoke test использует loopback и случайный свободный порт.

## Proxy trust и readiness

HAProxy удаляет входные XFF, X-Real-IP и Forwarded, затем записывает XFF из
socket source и `X-Forwarded-Proto: https`. App принимает XFF только от peer из
`TRUSTED_PROXY_CIDRS`. Для нескольких доверенных hops цепочка разбирается
справа налево до первого недоверенного адреса; malformed chain целиком
игнорируется. Ограничены длина заголовка и число hops, IPv4-mapped IPv6
нормализуется. X-Real-IP никогда не служит fallback. Rate limiter использует
только нормализованный RemoteAddr. При `TRUST_PROXY=true` пустой allowlist —
ошибка конфигурации. Dev с `TRUST_PROXY=false` работает как раньше; старую
небезопасную настройку `true` без списка нужно явно исправить.

`/healthz` — liveness процесса, без DB/storage. `/readyz` с 3-секундным context
проверяет DB, writable storage, а в production также чистую schema 9 на primary,
даже если uploads выключены. Ошибки клиенту не раскрываются. Docker использует
`/app healthcheck --ready`, обычный `/app healthcheck` остаётся liveness.
HAProxy проверяет `/readyz` каждые 2 секунды и начинает с `fully-down`. Только
Docker unhealthy не управляет маршрутизацией: её выполняет proxy. Дополнительно
production readiness gate проверяет зависимости перед вызовом обычного handler,
так что промежуток между health checks не допускает запрос к неготовому handler.
Проверка не атомарна с последующими операциями: отказ после неё обрабатывается
обычными timeout/error paths A02/B1. Gate добавляет DB round trips и небольшой
write/remove probe на storage на каждый обычный запрос — учитывать при нагрузке.

## DB roles и существующие volumes

Порядок старта: DB healthy → db-bootstrap → migrate → db-grants → app ready →
proxy. Role provisioning — не init-only hook: он запускается отдельным сервисом
и работает с уже инициализированным volume. Приложение получает только
`runtime_dsn` и JWT, migrator — только `migration_dsn`; admin password доступен
DB и короткоживущим provisioning jobs. Ни один app/migrate процесс не superuser.

| Role | Полномочия |
|---|---|
| `gce_runtime` | CONNECT, USAGE public; SELECT/INSERT/UPDATE/DELETE для users, refresh_tokens, folders, files, shares; SELECT/INSERT/UPDATE для upload_operations; только SELECT schema_migrations |
| `gce_migration` | Владелец application tables/functions/schema; CREATE schema в текущей DB, DDL; без SUPERUSER/CREATEDB/CREATEROLE/REPLICATION/BYPASSRLS |
| Bootstrap administrator | Первичная настройка roles, transfer ownership, backup/restore; не передаётся app |

Runtime не получает CREATE/TEMP/TRUNCATE/TRIGGER/REFERENCES, DELETE журнала,
изменение schema_migrations или членство migration role. Перед выдачей прав
снимаются старые runtime grants/memberships. Новые таблицы по умолчанию не
получают DML runtime: после миграций выполняется explicit grants step. Нужные
права новой функциональности должны добавляться осознанно. Production startup
дополнительно проверяет административные flags, CREATE/TEMP, schema CREATE и
членство в ролях-владельцах таблиц.

Для переноса dev/existing volumes: сделать согласованный backup, остановить
**все** старые app/writers/janitor/CLI, сохранить исходные volumes, настроить
точные external volume names, верный `DB_ADMIN_USER` и настоящий admin password.
`POSTGRES_PASSWORD_FILE` не меняет пароль существующего кластера. Генератор
создаёт пароль только для нового кластера; для старого заменить именно
`db_admin_password` на действующий или сначала выполнить контролируемую ротацию.
Все объекты `public` считаются application-owned и передаются migrator; схема
не должна содержать объекты других приложений. Не применять `REASSIGN OWNED BY
postgres` на shared cluster. PostgreSQL major должен остаться 16: смена image
major не обновляет PGDATA. PostgreSQL Alpine использует UID/GID 70, storage
приложения — 65532; проверить ownership offline. Не делать recursive chown live DB.

Ротация DB secrets: остановить ingress/app/CLI, обновить password-файлы и
соответствующие DSN-файлы согласованно, запустить bootstrap/migrate/grants,
затем app/proxy. JWT rotation отзывает существующие JWT и требует повторного
входа; не менять JWT при restore без осознанного решения. TLS обновлять через
замену защищённого файла и recreate proxy; проверить certificate chain/expiry.
При dirty migration оставить ingress выключенным, сохранить snapshot, установить
исход failed statement и применить проверенный repair. Не выполнять автоматический
force/reset и не откатывать journal migrations при существующих operations.

## Hardening и остановка

Все production services имеют read-only rootfs, `cap_drop: ALL`,
`no-new-privileges`, CPU/RAM/PID limits и ротацию контейнерных логов. App работает
UID 65532 с writable `/data` и ограниченным noexec tmpfs `/tmp`; DB UID 70 с
writable PGDATA/socket tmpfs, без runtime root. DB/app по 2 CPU, DB 1 GiB RAM,
app 768 MiB; proxy 1 CPU/128 MiB. Это стартовые budgets, не гарантия против A04:
нет новых staging/count quotas или глобального Argon2 admission. Проверить реальные
пики RAM, FD, shared memory, disk/inodes и backlog до публичного запуска.

App stop grace 1m покрывает 15s HTTP shutdown, 5s resolution, до 30s worker I/O
и запас. B1 join/dependency ownership сохраняются. HAProxy hard-stop 55s, grace
1m; DB grace 1m. Долгая активная передача при обслуживании может прерваться;
обещания дождаться 12-часового download при stop нет. Зависший FS syscall может
потребовать SIGKILL, и это не power-loss гарантия A13.

## Backup и restore

Поддерживается согласованный **offline** backup: `scripts/backup.py` останавливает
proxy/app, проверяет отсутствие других работающих project containers (включая
one-offs), других DB clients и prepared transactions. Во время процедуры нельзя
запускать writers/admin DML, старые replicas или maintenance из другого проекта/
хоста. Проверки не являются distributed fencing против администратора, который
может открыть новое соединение. Для multi-writer deployment нужен общий barrier
до запуска скрипта. Нельзя копировать DB и files независимо при активных uploads.

```sh
mkdir -m 700 backups
python3 scripts/backup.py --env-file .env.prod backup backups/2026-11-07
python3 scripts/backup.py verify backups/2026-11-07
# После проверки переноса backup на отдельный носитель:
docker compose --env-file .env.prod -f docker-compose.prod.yml up -d --wait app proxy
```

Набор: custom-format `pg_dump` всей DB (включая upload_operations и
schema_migrations), tar **всего** `/data`, включая `objects/.tmp`, CSV всех files
(включая trash), CSV полного журнала, manifest с SHA-256 каждого артефакта и
версией app image. Проверка пересчитывает blob size/SHA-256 по каждой metadata
строке, сверяет committed identity/owner/file/key/hash с journal и сохраняет
pending/aborted/staging/неизвестные blobs. Terminal journal rows не сокращаются.
Hard links корректно учитываются; symlinks, devices и выходы за archive root
отвергаются. Manifest обнаруживает случайную порчу, но не заменяет подпись/
аутентифицированное шифрование. Backup содержит password hashes, TOTP, tokens и
имена файлов: mode 0700/0600, encryption, off-host copy и контроль доступа обязательны.
Рекомендуемая retention: 7 дневных + 4 недельных наборов, никогда не удалять
последний проверенный набор; journal внутри каждого набора сохраняется целиком.

Сначала перестать принимать uploads, затем остановить процессы. Незавершённые
uploads могут быть отменены при stop; после восстановления pending не становится
committed по наличию blob. A02 resolver/worker после проверки восстанавливает
обычную обработку истечения срока. Сами clients могут повторить независимый POST
и создать дубликат: HTTP exactly-once не добавлялся. Не удалять .tmp по mtime.

Restore выполнять в **новые пустые volumes**, отдельный project и без app/proxy.
Установить тот же app image, PostgreSQL major и конфигурацию, вернуть секреты из
escrow; поменять volume names в отдельном env-файле восстановления.

```sh
python3 scripts/backup.py --env-file .env.recovery restore backups/2026-11-07
# Скрипт оставляет writers выключенными и при успехе, и при ошибке.
docker compose --env-file .env.recovery -f docker-compose.prod.yml up -d --wait app proxy
```

Перед записью скрипт проверяет manifest, blobs/journal и пустоту DB/storage.
Восстанавливает dump под migration owner, повторяет grants, извлекает storage,
побайтно сравнивает выгрузки metadata/journal и заново читает восстановленный
volume для SHA-256 **всех** файлов, включая staging; выполняет read-only `app fsck`.
После запуска дополнительно проверить `/readyz`, authenticated download и SHA-256
известного файла, Range/HEAD и действующую share-ссылку на стенде. Проверить
pending/aborted backlog и отсутствие старых writers **до** включения cleanup.
Не комбинировать более старую DB с более новым storage и наоборот; при вынужденном
несогласованном восстановлении оставить app/workers выключенными и исследовать
на копии. Destructive fsck не является repair-процедурой.

RPO: целевой максимум 24h при ежедневном успешно проверенном и вынесенном off-host
наборе. Реальный RPO — возраст последнего такого набора; failure backup немедленно
нарушает цель. WAL archiving/PITR и online snapshots этим пакетом не реализуются.
RTO: начальная цель 4h для согласованного deployment до 100 GiB; она требует
измеренного drill на целевом диске, включает перенос, полное хеширование, restore,
fsck и HTTP-проверку. Это эксплуатационная цель, не измеренная гарантия. Полное
чтение и offline copies требуют достаточно времени, свободного диска и RAM для
индекса archive/CSV; большой dataset требует отдельного capacity plan. Репетиция
не реже ежемесячно и после смены storage/major/image. Практическая автоматизация
drill: `python3 test/acceptance/b2_smoke.py --version b2-test` после build текущего
image; создаёт два свежих project/volume набора, не использует production data.

## Диагностика и метрики

Без новых Go dependencies: Prometheus text endpoint `/metrics` включается через
`METRICS_ENABLED=true`; в dev default false. HAProxy блокирует endpoint, включая
percent-encoded путь. Внутренний scrape разрешён только доверенным операторам
private network; для ручной диагностики distroless image:

```sh
docker compose --env-file .env.prod -f docker-compose.prod.yml exec app /app healthcheck
docker compose --env-file .env.prod -f docker-compose.prod.yml exec app /app healthcheck --ready
docker compose --env-file .env.prod -f docker-compose.prod.yml exec app /app diagnostics
docker compose --env-file .env.prod -f docker-compose.prod.yml logs --tail=100 app proxy
```

Метрики: uptime/goroutines/heap, HTTP in-flight по трём фиксированным категориям,
status classes, latency histogram, DB pool open/in-use/idle/wait count/wait duration,
disk available bytes/inodes/stat success, janitor attempt/last successful pass/errors,
upload unknown/errors/committed, cached journal bytes/budget/pending, cleanup due/lag,
pending lag и timestamp cached sample. No URL/IP/user/share-token labels; HAProxy
log-format не содержит URL. Wrapper сохраняет ResponseController через Unwrap.
Scrape не выполняет полный SQL journal scan или filesystem walk: journal sample
берётся из существующего reconciler. Контролировать возраст sample, а не считать
старые значения нулями. Orphan bytes доступны в read-only `app fsck`; дорогой
полный scan не выполняется автоматически в online metrics. Janitor last success
означает успешный pass, не доказательство отсутствия orphan/недоступных victims.

Начальные alerts: readiness!=200; рост 5xx/unknown; DB pool wait; disk/inodes <15%;
journal >80% capacity; overdue cleanup/pending; reconciler sample старше нескольких
metrics intervals; janitor last success старше двух интервалов; возраст off-host
backup >24h; certificate expiry <14d. Пороги уточнить по baseline. Rate limiter
остаётся локальным процессу: масштабирование replicas требует отдельной общей
политики, не доверия произвольным XFF.

## Проверки

Go regression tests: `proxy_test.go`, `proxy_rate_test.go`, `production_test.go`,
`readiness_test.go`, `diagnostics/metrics_test.go`. Python проверки:
`python3 -m unittest discover -s test/acceptance -p b2_test.py -v` — backup corruption,
metadata/journal/hash, staging/hardlink/path safety, production Compose contract и
сохранность dev Compose. Docker smoke проверяет настоящий TLS ingress, spoofed XFF
rate limiting, runtime DDL/TEMP/SET ROLE/journal/schema-migration запреты, отказ DB,
liveness/readiness, dump + restore в чистое окружение и скачивание с SHA-256.

Проверки в текущем sandbox:

| Проверка | Результат |
|---|---|
| Python backup/Compose regression tests (11) | PASS |
| Изолированные proxy tests, включая direct access/IPv6/XFF | PASS, в том числе `-race` и `go vet` |
| `go test ./internal/diagnostics`, `-race`, `go vet` | PASS |
| `go test ./...`, `go vet ./...`, целевые пакеты с внешними imports | BLOCKED: module cache пуст, сеть sandbox запрещена |
| `docker info`, container startup / integration / restore drill | BLOCKED: Docker socket permission denied |
| Попытка локального PostgreSQL 18.6 | initdb PASS; запуск BLOCKED: Unix socket operation not permitted |
| Shell/Python syntax, `git diff --check` | PASS |

Проверка rendered Compose не доказывает container startup; unit verification
backup не считается выполненной репетицией PostgreSQL restore. SQL grants,
PostgreSQL 16 restore, HAProxy configuration/startup и runtime DB outage нужно
подтвердить `b2_smoke.py` в окружении с Docker. До этого production-приёмка
не считается завершённой.

Основания для выбранных настроек: [HAProxy init-state/health checks](https://docs.haproxy.org/3.2/configuration.html#5.2-init-state),
[PostgreSQL privileges/ownership](https://www.postgresql.org/docs/16/ddl-priv.html),
[default privileges](https://www.postgresql.org/docs/16/sql-alterdefaultprivileges.html),
[официальный PostgreSQL Alpine Dockerfile](https://github.com/docker-library/postgres/blob/master/16/alpine3.23/Dockerfile).
