# Установка и эксплуатация lightweight

Подтверждённый минимум для всей системы с Docker, PostgreSQL и HAProxy составляет **768 МиБ RAM и 1 vCPU**. На 512 МиБ пиковая проверка Argon2id приводила к системному OOM. Профиль рассчитан на Linux amd64, rootful Docker Engine 29.7+ с cgroup v2, Compose v2, один экземпляр GoCloudEngine, один PostgreSQL 16 или 17 и локальное хранилище. HAProxy 3.0+ работает на хосте. Для подготовки секретов и backup используется Python 3. Проверьте запас ресурсов с реальным объёмом данных и службами своего VPS. [Результаты испытаний](BETA6_BENCHMARKS.md)

В Compose постоянно работают `app` и `db`. Портов на хосте у них нет. HAProxy принимает TLS и открывает Unix-сокет из выделенного каталога. Приложение сверяет Linux UID соединения с `TLS_PROXY_UID`. Требуется отдельный пользователь прокси. Этот профиль проверен с отображением UID rootful Docker по умолчанию. Для user namespace remapping или rootless Docker нужен отдельный стенд проверки идентификаторов и прав. [Профиль Compose](../docker-compose.lightweight.yml)

## Чистая установка

1. Получите установочный архив, архив образа, `image.json` и `SHA256SUMS` из доверенного канала. Сверьте контрольные суммы и загрузите образ. Для локального комплекта Beta 6 команды выполняются в каталоге комплекта.

   ```sh
   sha256sum -c SHA256SUMS
   sudo docker image load -i gocloudengine-v0.1.0-beta.6-linux-amd64-image.tar.gz
   sudo docker image inspect --format '{{.Id}}' gocloudengine:v0.1.0-beta.6
   tar -xzf gocloudengine-v0.1.0-beta.6-linux-amd64-lightweight.tar.gz
   cd gocloudengine
   ```

   Сверьте ID из `docker image inspect` с `archive_manifest_digest` из `image.json`. Docker с классическим image store показывает `config_digest`. Для установки из реестра укажите в `APP_IMAGE` полный адрес вида `registry.example/org/gocloudengine:v0.1.0-beta.6@sha256:<manifest-digest>` и скачайте именно эту ссылку через `docker pull`. Compose использует уже загруженные образы.

2. Скопируйте шаблон. Укажите публичный HTTPS URL, пути, имена новых томов и UID процесса `haproxy` из `id -u haproxy`. Файл переменных храните с режимом 0600. Оставьте `UPLOAD_ROLLOUT_ENABLED=false`.

   ```sh
   cp deploy/lightweight.env.example .env.lightweight
   chmod 600 .env.lightweight
   gce() { sudo docker compose --env-file "$PWD/.env.lightweight" -f "$PWD/docker-compose.lightweight.yml" "$@"; }
   gce config --quiet
   ```

3. Создайте секреты один раз. Подставьте значение `PROD_SECRETS_DIR` из конфигурации для своего сервера. Храните зашифрованную копию секретов отдельно от сервера. Используйте один способ запуска Docker для всего runbook и оператора с доступом к env-файлу, секретам и копиям.

   ```sh
   sudo python3 scripts/prod-secrets.py /var/lib/gocloudengine/secrets
   ```

   Генератор прерывается при наличии файлов учётных данных. При частично подготовленном каталоге сначала установите, использовал ли его PostgreSQL. Установку можно продолжить с полным набором исходных секретов. Для действительно новой установки можно выбрать другой пустой каталог.

4. Создайте выделенный каталог сокета, если он ещё отсутствует. Для существующего каталога проверьте владельца `65532`, группу процесса `haproxy` и режим `2710` через `stat -c '%u:%g %a %F' /var/lib/gocloudengine/ingress`. Разрешение на поиск в каталоге давайте только выделенной группе прокси. Совместите путь с `INGRESS_DIR` и конфигурацией HAProxy.

   ```sh
   sudo install -d -o 65532 -g "$(id -g haproxy)" -m 2710 /var/lib/gocloudengine/ingress
   sudo docker volume create gocloudengine-lightweight-pg
   sudo docker volume create gocloudengine-lightweight-files
   sudo docker pull --platform linux/amd64 postgres:16-alpine@sha256:aa6cb33cf4c19c765cefcf48d96176258800870a9a1e930ad126200f9d825139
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

6. Создайте первого пользователя через закрытый stdin. Повторный запуск для того же email вернёт конфликт. Для смены пароля используется CLI `user reset-password` с тем же способом ввода.

   ```sh
   read -rs -p 'Пароль: ' new_password
   printf '\n'
   printf '%s\n' "$new_password" | gce run --rm --no-deps -T app user create --email operator@example.org --password-stdin
   unset new_password
   ```

7. Установите PEM с цепочкой сертификатов и ключом для публичного имени в `/etc/haproxy/gocloudengine.pem` с владельцем root и режимом 0600. На выделенном хосте установите `deploy/haproxy.lightweight.cfg` в `/etc/haproxy/haproxy.cfg`. Для общего HAProxy добавьте отдельные frontend/backend, сохранив ограничения и очистку заголовков. Проверьте конфигурацию `sudo haproxy -c -f /etc/haproxy/haproxy.cfg` и примените её через systemd. Настройте обновление сертификата с повторной проверкой и reload. Затем проверьте `curl --fail https://cloud.example.org/readyz`, вход и закрытый `/metrics` с ответом 404. При проверке публичного TLS используйте доверенную цепочку сертификата.

## Активация A02

Запуск с закрытым upload gate позволяет проверить readiness, вход, метаданные и чтение. Остановите старые writers и maintenance, сохраните согласованную копию. Включите A02 на изолированном стенде с тестовыми данными и сопоставимым хранилищем. Измерьте проход 1 ГиБ через TLS, минимальный темп передачи, максимальную паузу, fsync публикации и повторный SHA-256 перед COMMIT. Подтвердите `UPLOAD_FINALIZE_MARGIN` для реального носителя. HAProxy использует idle timeout 2 минуты. Абсолютное время операции задаёт A02 в приложении.

Задайте измеренный предел `UPLOAD_JOURNAL_MAX_BYTES`, резервы диска, inode и staging с учётом роста PostgreSQL, WAL и копий. Для двух параллельных загрузок при лимите файла 1 ГиБ резерв staging составляет 2 ГиБ. Строки завершённых операций остаются в журнале. Переключите `UPLOAD_ROLLOUT_ENABLED=true` и примените `gce up -d --wait --no-deps app`. На тестовом аккаунте проверьте 201, скачивание с совпадающим SHA-256, запись `committed`, контролируемый отказ при переполнении и обработку прерванной загрузки. Убедитесь в свежести метрик reconciler и отсутствии растущего backlog перед открытием трафика. [Протокол приёмки A02](A02_STAGE7.md)

## Обновление Beta 3 и Beta 5

1. Запишите версии приложения и PostgreSQL, имена всех томов и каталог секретов. Подготовьте прежний образ и согласованную offline-копию до смены контейнеров. Закройте ingress и остановите все процессы приложения, включая ручные задачи. Прогоните обновление на восстановленной копии.
2. Сохраните исходные секреты или восстановите их из escrow. При переносе копии выберите отдельный Compose project, новые пустые тома и защищённый сокет. Для обновления на месте укажите прежние имена томов и тот же major PostgreSQL. При смене профиля остановите прежний контейнер DB после снятия копии и до подключения его тома к новой установке.
3. Выполните `db-bootstrap`, `migrate`, `db-grants` из чистой установки. Проверьте `gce run --rm --no-deps -T migrate migrate version` и SQL-версию схемы с `dirty=false`. Образ Beta 7 после ручной приёмки требует схему 14. При dirty marker или неопределённом исходе остановите запуск и проверьте primary и recovery point. [Переход на схему 14](BETA7_IMPLEMENTATION.md#переход-на-схему-14)
4. Запустите app с закрытым upload gate. Проверьте readiness, пароль, TOTP, квоту, активную публичную ссылку, корзину и скачивание с контрольной суммой. После этого пройдите приёмку A02 и откройте трафик.
5. Если нужен откат, проверьте совместимость бинарника со схемой и журналом либо восстановите обе части сохранённой копии на новой цели. Согласуйте RPO с владельцем данных. Исключите одновременный запуск старых и новых writers. Сохраните исходные тома и журналы для диагностики.

## Резервное копирование и восстановление

Создайте защищённый каталог на отдельном дисковом носителе. Для больших копий проверьте тип файловой системы и свободное место через `df -hT`. Согласуйте окно простоя, закройте запись и остановите внешних writers и maintenance. Скрипт останавливает app, проверяет quiescence, сохраняет PostgreSQL с журналом, всё дерево blob и staging, CSV метаданных и SHA-256. HAProxy на хосте остаётся запущен и выдаёт 503 для недоступного backend. Копии содержат чувствительные данные. Храните их в зашифрованном виде с ограниченным доступом и проверяйте после передачи.

```sh
mkdir -m 700 backups
sudo python3 scripts/backup.py --profile lightweight backup backups/pre-upgrade
sudo python3 scripts/backup.py verify backups/pre-upgrade
```

Для восстановления подготовьте новую пару пустых томов, отдельный Compose project, новый сокет и env-файл с подходящими секретами и соответствующим PostgreSQL. Сохраните контроль над исходными томами. Запустите один `restore`, затем проверьте чистую версию схемы. Для копии Beta 3 выполните миграцию 13 перед запуском. Скрипт сверяет все восстановленные байты, CSV и выполняет read-only `fsck`. При ошибке оставьте writers выключенными и установите причину на копии. Для повторной попытки возьмите новую пустую пару.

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
