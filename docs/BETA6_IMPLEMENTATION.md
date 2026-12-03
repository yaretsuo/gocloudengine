# Beta 6 · Lightweight & Deployment

`v0.1.0-beta.6` разработана в `feature/beta6-lightweight` от `9f7be93` ветки Beta 5. Схема PostgreSQL — 13. Публичный API и встроенный веб-клиент сохраняют поведение Beta 5. PostgreSQL 16/17 остаются поддерживаемыми целями.

Минимальный профиль, подтвердивший обычную нагрузку, пиковый вход и обслуживание, — **768 МиБ RAM на весь сервер, 1 vCPU**, Linux amd64 и локальное хранилище. Пиковая проверка на 512 МиБ закончилась системным OOM и после освобождения heap. [Замеры и ограничения](BETA6_BENCHMARKS.md)

- Чистая установка из локального образа, HTTPS, обновление, backup, восстановление и удаление контейнеров описаны в эксплуатационной инструкции. [Установка и эксплуатация](LIGHTWEIGHT.md)
- Методика, baseline, результаты VM и подтверждённый системный бюджет приведены отдельно. [Отчёт измерений](BETA6_BENCHMARKS.md)

## Профиль

`docker-compose.lightweight.yml` использует два постоянных контейнера, одну закрытую Docker-сеть без host gateway address и два внешних именованных тома. App и PostgreSQL работают с UID 65532 и 70 соответственно. Подготовка ролей, миграция, grants и операции с хранилищем запускаются по требованию. Есть пределы cgroup памяти, CPU и PID, read-only rootfs и сброс capabilities. Compose сохраняет прежний альтернативный production с контейнерным TLS. [Lightweight Compose](../docker-compose.lightweight.yml) · [Альтернативный production](../docker-compose.prod.yml)

Host HAProxy открывает Unix-сокет из выделенного каталога. Права 2710 на каталог и 0660 на сокет ограничивают доступ. На принятом соединении Linux `SO_PEERCRED` подтверждает конкретный UID настроенного non-root прокси. UID app получает локальные health/readiness/metrics, остальной трафик требует проверенного proxy и HTTPS. App удерживает flock каталога до завершения handlers и фоновых задач. После потери процесса новый экземпляр может восстановить stale socket. Путь с обычным файлом или ссылкой вызывает ошибку запуска. [Unix-слушатель](../cmd/app/ingress_linux.go) · [Proxy trust](../internal/httpx/proxy.go)

HAProxy принимает TLS 1.2+, чистит `Forwarded`, `X-Forwarded-*`, `X-Real-IP` и входящий request ID. Он передаёт IP TLS-клиента и `https`, добавляет HSTS и записывает статусы, байты и длительность. Запросы к `/metrics`, включая URL-encoded путь, закрыты в HAProxy. Приложение дополнительно закрывает этот endpoint для UID прокси. Операционная команда `diagnostics` читает его через сокет от UID приложения. [HAProxy](../deploy/haproxy.lightweight.cfg)

Ingress ограничивает подключения, HTTP/2 streams и очередь backend, с 10 секундами на заголовки и 2 минутами inactivity на чтение и запись. Тела и ответы передаются потоком. A02 продолжает задавать бюджет операции, read deadline и этапы admission/commit/resolution. Download сохраняет HTTP Range, write deadline и ограниченный срок native ticket. [Протоколы A02 и B8](A02_STAGE7.md) · [Обработчик скачивания](../internal/httpx/download.go)

## Лимиты и обоснование

| Ресурс | Lightweight |
| --- | --- |
| App | 352 МиБ cgroup без swap, 1 CPU, `GOMAXPROCS=1`, Go soft limit 304 МиБ, штатный GOGC 100 |
| Доступ к PostgreSQL | 6 открытых и 2 idle соединения. Пределы исходного профиля 20/10. Один connection может удерживаться для advisory lock reconciler. |
| PostgreSQL | 112 МиБ без swap, 0,75 CPU, `max_connections=16`, из них штатный резерв администратора 3. |
| Shared/query memory | 32 МиБ shared buffers, 2 МиБ work_mem на узел плана, 16 МиБ maintenance, 8 МиБ на worker autovacuum, до двух workers. Effective cache 128 МиБ используется оценщиком планов. |
| WAL | Сохранены 5 минут между плановыми checkpoint, 80 МиБ min и 1 ГиБ max WAL, включены fsync, synchronous_commit и full_page_writes. |
| Фоновые задачи | Reconciler начинает следующий проход с задержкой 5 секунд и максимум двумя workers. Heartbeat, rate limit, срок завершения и бессрочный recheck сохраняются. Janitor сохраняет штатное расписание и bounded pass. |
| Загрузка | 2 активных uploads, по 1 на аккаунт. По умолчанию 1 ГиБ на файл, 2 ГиБ зарезервированного staging, минимум 1 ГиБ и 1024 inode свободно. |
| Авторизация | Один активный Argon2id и два ожидающих. Новый пароль использует 64 МиБ, допускаемая проверка существующего PHC — 256 МиБ на слот. |

Ограничение пула оставляет соединения для readiness, worker, обеих передач и коротких API. Исходная короткая нагрузка использовала три соединения без ожиданий. Ограничения PgGUC выбраны для одного CPU и проверены на планах каталога, с ограниченным per-node sort и измерением migration/backup. При 30 000 объектов поиск, страницы и корзина использовали ожидаемые индексы, небольшие sort buffers и обход ограниченной страницы. Изменения SQL, индексов и потоковых copy path не потребовались. [Настройки PostgreSQL](../deploy/postgres/lightweight.conf) · [Измерения](BETA6_BENCHMARKS.md)

GOMEMLIMIT задаёт мягкий предел Go heap и служебной памяти рантайма. При первом пике на 768 МиБ cgroup убила приложение во время перехода от обычных входов к Argon2id на 256 МиБ. Lightweight включает `ARGON2_RECLAIM_HEAP`. Для сохранённых PHC тяжелее штатных 64 МиБ приложение синхронно освобождает неиспользуемый heap до вычисления и после него. Обе сборки проходят внутри того же слота B3. Политика новых паролей, проверка хеша, очередь и допустимые work factors сохранены. Обычные 64-МиБ хеши используют прежний расчёт без принудительной сборки. [Хеширование и освобождение памяти](../internal/users/password.go) · [Argon2id и резервы B3](B3_IMPLEMENTATION.md)

Admission B3 по-прежнему проверяет staging, свободные байты, inode и квоты до начала записи. [A02](A02_STAGE7.md)

Гарантии публикации без перезаписи, fsync, квота, неизменяемые исходы журнала, разрешение неизвестного COMMIT и безопасное восстановление файлов работают через прежние точки входа. Ограничения данного профиля относятся к одному экземпляру и одному согласованному локальному хранилищу. [A02](A02_STAGE7.md) · [B6](B6_IMPLEMENTATION.md)

## Offline backup и комплект

`scripts/backup.py --profile lightweight` проверяет quiescence, останавливает app и оставляет хостовый TLS на месте. Верификатор читает CSV построчно, проверяет каждый blob и сверяет записи с соответствующими строками журнала. Restore повторно читает все восстановленные blob и staging через поток tar. Порядок grants, сверка CSV и read-only fsck общие с production. Объём индексов в Python зависит от количества файлов и строк журнала. [Скрипт](../scripts/backup.py)

Механизм локальной дистрибуции состоит из образа Linux amd64 с фиксированной версией, архива инструкций и Compose, `image.json` с config digest и SHA-256 для всех файлов. Утилита проверяет совпадение версии, revision и непривилегированного пользователя образа с чистым checkout. Реестровая установка фиксирует digest манифеста в `APP_IMAGE`. [Упаковка](../scripts/ci/bundle.py) · [Установка из архива и реестра](LIGHTWEIGHT.md#чистая-установка)

```sh
git archive HEAD | docker build --platform linux/amd64 --provenance=false \
  --build-arg VERSION=v0.1.0-beta.6 --build-arg "REVISION=$(git rev-parse HEAD)" \
  -t gocloudengine:v0.1.0-beta.6 -
python3 scripts/ci/bundle.py --version v0.1.0-beta.6 --output artifacts/beta6/distribution
```

## Локальная приёмка

| Проверка | Результат |
| --- | --- |
| Go unit, race, vet и tagged vet | Unit и race по 247 тестов после исправления Argon2id. Vet прошёл с интеграционным тегом и без него. |
| Lint baseline и зависимости | 399 прежних findings, 0 новых. Go format, tidy, verify и pins прошли. |
| PostgreSQL 16.15 / 17.11 с race | По 125 тестов, по 39 критических повторов A02/B3/B4/B6/B7 и корзины. |
| Chromium и Firefox | В каждом 5 Beta 4, 3 Beta 5, 4 навигации и 7 каталога. Chromium также 16 B4/B5 fixtures и 6 B7/B8 на реальном backend. |
| JS, Python, assets | 39 JS, 42 acceptance Python, 39 CI Python. Контрольные суммы и воспроизводимый Tailwind прошли. |
| Dev и production smoke | Dev A02 gate, rollback guard и lifecycle. Production TLS, proxy trust, runtime grants и парный restore SHA-256. |
| Lightweight, обновление и восстановление | Beta 3 → Beta 6 на PG16 со схемой 12 → 13. Beta 5 → Beta 6 с логическим restore на PG17 и чистой схемой 13. Проверены пароль, TOTP, квота, файлы и папки, ссылки, корзина, журнал и SHA-256. |
| TLS, peer UID, приложения и роли | Unix-клиент с отличающимся UID получил 403 при подделке forwarded-заголовков. Метрики и profiling закрыты снаружи. Через TLS и HTTP/2 загружен и скачан 1 ГиБ с одинаковым SHA-256. Проверены non-root UID, отсутствие секретов в логах и отказ в лишних правах runtime. |
| Производительность | Три 15-минутных замера простоя и три часовых прогона. Повторный пиковый вход прошёл на 768 МиБ и 1 ГиБ. На 512 МиБ зафиксирован системный OOM. [Результаты](BETA6_BENCHMARKS.md) |
| Локальные security gates | Runtime и test прошли по исходной политике. Блокирующих и достижимых находок нет, сырые отчёты сохранены. |
| Форматирование и fuzz | `git diff --check` и пять штатных fuzz-проверок прошли. |

Тестовые логи лежат в `artifacts/beta6/`, Go JSON-события в `artifacts/{unit,race,integration-pg16,integration-pg17,critical-pg16,critical-pg17}/`. Первое выполнение старых Chromium fixtures искало `/usr/bin/chromium`. Повтор с закреплённым Headless Shell прошёл. GitHub CI для этой ветки и её предшественниц ожидает отдельной проверки.

## Ручная приёмка

1. Развернуть комплект по инструкции на отдельной цели, сверить digest образа, версию схемы, UID и публичный TLS. Проверить локальный `diagnostics`, закрытый `/metrics` и недоступность портов app/db извне.
2. На сопоставимом диске пройти проверку A02 и включить запись на тестовых данных. Замерить idle, 1 ГиБ upload/download, пиковый вход с самым тяжёлым фактическим PHC и запас `MemAvailable`.
3. Создать пользователя, настроить TOTP, открыть большой каталог и проверить внешний drop, Back/Forward и браузерное скачивание. Создать ссылку, пройти Range и убедиться в изоляции второго аккаунта.
4. Остановить writers, сделать и восстановить копию на новых томах. Сверить SHA-256 исходных и восстановленных файлов, квоту, историю корзины, действующую ссылку и выбранные строки журнала.

Следующий обязательный этап — **Beta 7 · Design, Motion & Performance**. [Дорожная карта](ROADMAP_1.0.md)
