# Установка и эксплуатация lightweight

Для RC1 требуется минимум **1 ГиБ RAM и 1 vCPU** на весь сервер, включая Docker, PostgreSQL и HAProxy. Рекомендуется **2 ГиБ RAM**. Профиль **768 МиБ** экспериментальный и не поддерживается. На нём пиковый запас опускался до 59,43 МиБ при цели 64 МиБ. [Приёмка RC1](RC1_ACCEPTANCE.md)

Для RC3 1 ГиБ RAM и 1 vCPU — целевой профиль финальной приёмки. Используйте артефакты одной сборки кандидата. [Матрица RC3](RC3_ACCEPTANCE.md)

Профиль рассчитан на Linux amd64, rootful Docker Engine 29.7+ с cgroup v2, Docker Compose, один экземпляр GoCloudEngine, PostgreSQL 16 или 17 и локальное хранилище. HAProxy 3.0+ работает на хосте. Для подготовки секретов и backup используется Python 3. [Исторические результаты Beta 6](BETA6_BENCHMARKS.md)

В Compose постоянно работают `app` и `db`. Портов на хосте у них нет. HAProxy принимает TLS и открывает Unix-сокет из выделенного каталога. Приложение сверяет Linux UID соединения с `TLS_PROXY_UID`. Требуется отдельный пользователь прокси. Этот профиль проверен с отображением UID rootful Docker по умолчанию. Для user namespace remapping или rootless Docker нужен отдельный стенд проверки идентификаторов и прав. [Профиль Compose](../docker-compose.lightweight.yml)

## Чистая установка

1. Проверьте контрольные суммы, распакуйте установочный архив и загрузите образ по инструкции. Укажите тег загруженного образа в `APP_IMAGE`. Для версии из реестра зафиксируйте опубликованный digest в `APP_IMAGE`. [Установочный комплект](INSTALL.md#установочный-комплект)

2. Скопируйте шаблон. Укажите публичный HTTPS URL, пути, имена новых томов и UID процесса `haproxy` из `id -u haproxy`. Файл переменных храните с режимом 0600. Оставьте `UPLOAD_ROLLOUT_ENABLED=false`.

   ```sh
   cp deploy/lightweight.env.example .env.lightweight
   chmod 600 .env.lightweight
   gce() { sudo docker compose --env-file "$PWD/.env.lightweight" -f "$PWD/docker-compose.lightweight.yml" "$@"; }
   gce config --quiet
   ```

3. Создайте секреты один раз. Подставьте значение `PROD_SECRETS_DIR` из конфигурации для своего сервера. Храните зашифрованную копию секретов отдельно от сервера. Используйте один способ запуска Docker для всего runbook и оператора с доступом к env-файлу, секретам и копиям.

   ```sh
   sudo install -d -o root -g "$(id -g haproxy)" -m 0710 /var/lib/gocloudengine
   sudo python3 scripts/prod-secrets.py /var/lib/gocloudengine/secrets
   ```

   Процессу HAProxy нужно право поиска по всему пути к Unix-сокету. Для путей из шаблона каталог `/var/lib/gocloudengine` даёт это право группе `haproxy`. Каталог `secrets` остаётся доступен только владельцу. При своих путях проверьте права каждого родительского каталога.

   Генератор прерывается при наличии файлов учётных данных. При частично подготовленном каталоге сначала установите, использовал ли его PostgreSQL. Установку можно продолжить с полным набором исходных секретов. Для действительно новой установки можно выбрать другой пустой каталог.

4. Создайте выделенный каталог сокета, если он ещё отсутствует. Для существующего каталога проверьте владельца `65532`, группу процесса `haproxy` и режим `2710` через `stat -c '%u:%g %a %F' /var/lib/gocloudengine/ingress`. Разрешение на поиск в каталоге давайте только выделенной группе прокси. Совместите путь с `INGRESS_DIR` и конфигурацией HAProxy.

   ```sh
   sudo install -d -o 65532 -g "$(id -g haproxy)" -m 2710 /var/lib/gocloudengine/ingress
   sudo docker volume create gocloudengine-lightweight-pg
   sudo docker volume create gocloudengine-lightweight-files
   sudo docker pull --platform linux/amd64 postgres:16.16-alpine3.24@sha256:f2f98726820d0342055351c6e9d36e705f5bfffb3dd53ff556325114b08afb6d
   ```

   Имена должны совпадать с `PGDATA_VOLUME` и `FILES_VOLUME`. При использовании PG17 подставьте pinned image из шаблона и подготовьте том PG17. Пустые тома получают права из образов. Для существующего PostgreSQL проверьте major по `PG_VERSION` и владельца UID 70, а для файлового тома владельца UID 65532. При несовпадении приостановите запуск и разберите состояние на копии.

5. Запустите БД, подготовьте роли, примените миграции и выдайте права runtime. Пользователь БД `gce_migration` владеет схемой, а `gce_runtime` получает ограниченные DML-права.

   ```sh
   gce up -d --wait db &&
   gce run --rm --no-deps -T db-bootstrap </dev/null &&
   gce run --rm --no-deps -T migrate </dev/null &&
   gce run --rm --no-deps -T db-grants </dev/null &&
   gce up -d --wait --no-deps app &&
   gce exec -T app /app healthcheck --ready
   ```

6. Создайте первого пользователя с временным паролем через stdin. При первом входе пользователь выбирает постоянный пароль. Для сброса пароля используйте CLI `user reset-password` с тем же способом ввода.

   ```sh
   read -rs -p 'Временный пароль: ' new_password
   printf '\n'
   printf '%s\n' "$new_password" | gce run --rm --no-deps -T app user create --email operator@example.org --password-stdin
   unset new_password
   ```

   Для RC3 проверьте состояние первого назначения командой `gce exec -T app /app user status`. Если активного администратора ещё нет, назначьте существующий незаблокированный аккаунт командой `gce exec -T app /app user promote-admin --email operator@example.org`. После смены временного пароля подключите TOTP для административных записей. Срок хранения аудита задаётся через `AUDIT_RETENTION` в `.env.lightweight`. [Администрирование RC3](INSTALL.md#администрирование-rc3)

7. Установите PEM с цепочкой сертификатов и ключом для публичного имени в `/etc/haproxy/gocloudengine.pem` с владельцем root и режимом 0600. На выделенном хосте установите `deploy/haproxy.lightweight.cfg` в `/etc/haproxy/haproxy.cfg`. Для общего HAProxy добавьте отдельные frontend/backend, сохранив ограничения и очистку заголовков. Проверьте конфигурацию `sudo haproxy -c -f /etc/haproxy/haproxy.cfg` и примените её через systemd. Настройте обновление сертификата с повторной проверкой и reload. Затем проверьте `curl --fail https://cloud.example.org/readyz`, вход и закрытый `/metrics` с ответом 404. При проверке публичного TLS используйте доверенную цепочку сертификата.

## Активация A02

Для загрузок и maintenance RC3 нужна чистая схема 16. Перед включением `UPLOAD_ROLLOUT_ENABLED=true` задайте измеренный `UPLOAD_JOURNAL_MAX_BYTES` и проверьте T1, fsync, финализацию и скачивание по TLS на изолированном стенде с сопоставимым диском. HAProxy ограничивает простой до двух минут. Части и фоновая проверка используют отдельные конечные бюджеты в приложении. [Параметры](BETA7_LARGE_FILES.md#настройки)

В lightweight по умолчанию две reservations глобально и одна на аккаунт. Для новых установок `MAX_UPLOAD_BYTES=0`, `DEFAULT_QUOTA_BYTES=0` и `UPLOAD_STAGING_MAX_BYTES=0` включают отсутствие фиксированного файлового лимита, Unlimited для новых пользователей и расчёт staging по свободному месту. Положительные значения в рабочем env-файле сохраняют ограничения. Заранее оставьте ёмкость для PostgreSQL, WAL и копий. [Команды управления квотами](BETA7_LARGE_FILES.md#квоты)

## Обновление RC2 → RC3

Используйте согласованную копию схемы 15, отдельную пару томов и переход на схему 16 с закрытой записью. [Обновление и откат](UPGRADE.md)

## Резервное копирование и восстановление

Создайте защищённый каталог на отдельном дисковом носителе. Для больших копий проверьте тип файловой системы и свободное место через `df -hT`. Согласуйте окно простоя, закройте запись и остановите внешних writers и maintenance. Скрипт останавливает app, проверяет quiescence, сохраняет PostgreSQL с журналом, всё дерево blob и staging, CSV метаданных и SHA-256. Для схем 15 и 16 проверяются подтверждённые префиксы открытых загрузок. HAProxy на хосте остаётся запущен и выдаёт 503 для недоступного backend. Копии содержат чувствительные данные. Храните их в зашифрованном виде с ограниченным доступом и проверяйте после передачи.

```sh
mkdir -m 700 backups
sudo python3 scripts/backup.py --profile lightweight backup backups/pre-upgrade
sudo python3 scripts/backup.py verify backups/pre-upgrade
```

Для восстановления подготовьте новую пару пустых томов, отдельный Compose project, новый сокет и env-файл с подходящими секретами и соответствующим PostgreSQL. Сохраните исходные тома. Запустите один `restore`, затем примените миграции по инструкции до чистой схемы выбранной версии (16 для RC3). Скрипт сверяет все восстановленные байты, CSV и выполняет read-only `fsck`. При ошибке оставьте writers выключенными и установите причину на копии. Для повторной попытки возьмите новую пустую пару.

```sh
sudo python3 scripts/backup.py --profile lightweight --env-file .env.recovery restore backups/pre-upgrade
```

По окончании примените checklist обновления. Объём диска должен вмещать исходные данные, копию и целевые данные. Верификатор читает CSV по строкам и хранит индексы имён, хешей и ID операций. Измерьте расход RAM на своей базе и предусмотрите память для большой копии. Парная offline-процедура использует ограниченные права и отдельный миграционный доступ. Поддержка PITR требует отдельной процедуры. [Гарантии B2](B2_IMPLEMENTATION.md#backup-и-restore)

## Диагностика

- Прочитайте `gce ps`, `gce exec -T app /app healthcheck --ready` и `gce exec -T app /app diagnostics`. Смотрите heap, циклы GC, соединения и ожидание пула, staging и квоту, объём журнала и отставание cleanup.
- Проверьте системные логи HAProxy, `gce logs --tail 100 app db`, свободное место и inode через `df -h` и `df -i`. Сырые секреты, архивы и capability URL из обращений оставляйте вне диагностических журналов.
- При отказах проверьте `memory.events` каждого контейнера, OOM в журнале ядра и свободную память через `/proc/meminfo`. Перегрузка Argon2 и загрузок даёт 503 с кодом `resource_*`. IP rate limiter авторизации даёт 429. Неопределённый исход загрузки требует дождаться resolution и проверить каталог до повтора.
- Для целостности используйте `gce run --rm --no-deps -T app fsck </dev/null` после остановки writers. Ручное удаление staging и журнала нарушает протокол восстановления. [A02 и rollback](A02_STAGE7.md#rollback-и-восстановление)

## Удаление приложения

Закройте его TLS frontend и сначала сделайте проверенную копию. Выполните `gce stop app db`. Если нужны только файлы установки и данные, остановленные контейнеры можно снять через `gce rm app db db-bootstrap migrate db-grants`. Внешние тома, env-файл, ключи, сертификаты и резервные копии удаляются только как отдельная сознательная операция.
