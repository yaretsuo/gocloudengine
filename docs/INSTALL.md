# Установка GoCloudEngine v1.0.0-rc.1

GoCloudEngine использует Linux amd64, rootful Docker Engine 29.7+ с cgroup v2, Docker Compose, локальную файловую систему с hard links и работающим fsync и выделенную базу PostgreSQL. Для установки и резервного копирования нужен Python 3. Сохраняйте приложения и БД на одном хосте. Выделите дисковое место под пользовательские данные, активные резервы, PostgreSQL и WAL. Для восстановления на том же диске нужен объём для исходных данных, копии и восстановленной пары. [Lightweight с HAProxy на хосте](LIGHTWEIGHT.md)

Минимум для lightweight RC1 — **1 ГиБ RAM и 1 vCPU** на весь сервер. Рекомендуется **2 ГиБ RAM**. Профиль 768 МиБ экспериментальный и не поддерживается. [Приёмка RC1](RC1_ACCEPTANCE.md)

## Установочный комплект

Из одного выпуска возьмите архив образа, архив установки, `image.json` и контрольные суммы. Проверьте архивы до распаковки. Сравните ID загруженного образа с `archive_manifest_digest` в `image.json`. Классическое хранилище образов Docker показывает `config_digest`.

```sh
sha256sum -c SHA256SUMS
docker image load -i gocloudengine-v1.0.0-rc.1-linux-amd64-image.tar.gz
docker image inspect --format '{{.Id}}' gocloudengine:v1.0.0-rc.1
tar -xzf gocloudengine-v1.0.0-rc.1-linux-amd64-install.tar.gz
cd gocloudengine
```

Для установки из реестра возьмите опубликованный digest манифеста Linux amd64, задайте `APP_IMAGE=ghcr.io/yaretsuo/gocloudengine:v1.0.0-rc.1@sha256:<manifest-digest>` в env-файле выбранного профиля и загрузите эту точную ссылку через `docker pull --platform linux/amd64`. Для установки из архива оставьте локальный тег из шаблона.

## Production с HAProxy в контейнере

Понадобятся как минимум 2 vCPU для стандартных CPU-лимитов профиля. Лимиты трёх контейнеров составляют в сумме 1 920 МиБ RAM. На хосте также нужна память для Linux и Docker. Входящий порт 443 принимает HTTPS. PostgreSQL 16 включён в Compose и использует отдельный внешний том. [Топология и роли](B2_IMPLEMENTATION.md)

1. Скопируйте `deploy/production.env.example` в `.env.prod`, установите режим 0600, впишите публичное HTTPS-имя и выберите новые имена томов. При конфликте подсетей выберите согласованные значения `INGRESS_SUBNET`, `INGRESS_DYNAMIC_RANGE` и `PROXY_IP` из шаблона. Адрес прокси должен быть внутри подсети ingress и вне диапазона динамических адресов.
2. Создайте секреты командой ниже с путём из `PROD_SECRETS_DIR`. Установите сертификат с цепочкой и ключом в `TLS_PEM_FILE`. Директория секретов имеет режим 0700, PEM и файлы секретов для контейнеров имеют режим 0444 внутри неё. Сохраните зашифрованную копию учётных данных вне хоста.

   ```sh
   python3 scripts/prod-secrets.py /var/lib/gocloudengine/secrets
   docker volume create gocloudengine-prod-pgdata
   docker volume create gocloudengine-prod-files
   ```

3. Проверьте конфигурацию и запустите стек с уже загруженным образом приложения. При запуске Compose создаёт роли, применяет миграции и выдаёт права runtime. Оставьте загрузки выключенными при первом запуске.

   ```sh
   gce() { docker compose --env-file "$PWD/.env.prod" -f "$PWD/docker-compose.prod.yml" "$@"; }
   gce config --quiet
   gce up -d --wait --no-build
   gce exec -T app /app healthcheck --ready
   curl --fail https://cloud.example.org/readyz
   ```

4. Создайте первого пользователя через закрытый stdin, войдите через HTTPS и проверьте, что публичный `/metrics` возвращает 404. Используйте адрес своего пользователя и публичный URL.

   ```bash
   read -rs -p 'Пароль: ' new_password
   printf '\n'
   printf '%s\n' "$new_password" | gce exec -T app /app user create --email operator@example.org --password-stdin
   unset new_password
   ```

5. Проверьте rollout A02 на изолированной установке с сопоставимым диском. Измерьте бюджет журнала, укажите его в `UPLOAD_JOURNAL_MAX_BYTES`, включите `UPLOAD_ROLLOUT_ENABLED=true`, пересоздайте `app` и проверьте возобновление загрузки и SHA-256 скачанного файла. [Rollout A02](A02_STAGE7.md) · [Параметры загрузок](BETA7_LARGE_FILES.md)

Для переезда существующих данных используйте согласованную offline-копию и отдельную цель. [Обновление и восстановление](UPGRADE.md)
