# Установка GoCloudEngine

GoCloudEngine использует Linux amd64, rootful Docker Engine 29.7+ с cgroup v2, Docker Compose, локальную файловую систему с hard links и работающим fsync и выделенную базу PostgreSQL. Сохраняйте приложение и БД на одном хосте. Выделите дисковое место под пользовательские данные, активные резервы, PostgreSQL и WAL. Для восстановления на том же диске нужен объём для исходных данных, копии и восстановленной пары.

## Основная установка через standalone Compose

После обязательной проверки Stable релиза сохраните готовый digest-pinned `compose.yaml`
в отдельном каталоге `gocloudengine` и выполните `docker compose up -d`.
PostgreSQL, внутренние секреты, миграции и права доступа подготавливаются автоматически.
В Compose с `bootstrap-gateway` после readiness введите `http://127.0.0.1:8080/` в адресную строку
и создайте администратора. Более ранние комплекты используют setup token.
Для host reverse proxy сохраните `GCE_BOOTSTRAP_MODE=token` и используйте
[защищённую настройку с токеном](DOCKER_DEPLOYMENT.md#первоначальная-настройка).

- [Online installation](DOCKER_DEPLOYMENT.md#online-installation)
- [Offline installation](DOCKER_DEPLOYMENT.md#локальный-комплект-без-обращения-к-реестру)
- [Upgrade существующей установки](DOCKER_DEPLOYMENT.md#обновление)
- [Обязательная проверка подписи, provenance и OCI digest mapping](RELEASE_VERIFICATION.md)

Текущий кандидат v1.1.0 использует PostgreSQL 16.16 и чистую схему 19.
При обновлении с v1.0.1 сначала создайте проверенную offline-копию схемы 18
инструментами исходной версии. Для исторических комплектов RC5 и v1.0.1 Stable
требуется чистая схема 18. [Обновление и откат](UPGRADE.md) ·
[Резервное копирование и восстановление](DOCKER_DEPLOYMENT.md#backup-и-restore)

В исторической приёмке Stable ST.2 пройден 90-минутный тест базового OCI-стека
на полном headless Debian 13 хосте с **1 ГиБ RAM и 1 vCPU без swap**, включая
Linux и Docker. Использовался loopback HTTP без публичного TLS-прокси, со
штатными лимитами и внешним генератором нагрузки. Для текущего кандидата
требуется повторная системная приёмка этого профиля. Рекомендуется **2 ГиБ RAM**.
Требования production Compose с контейнерным HAProxy приведены ниже.
[Развёртывание OCI и границы приёмки](DOCKER_DEPLOYMENT.md)

## Установочный комплект для дополнительного production-профиля

Далее приведены инструкции для production Compose с HAProxy. Для его установки
и резервного копирования используется Python 3. Также доступен [lightweight-профиль](LIGHTWEIGHT.md).

Для Stable возьмите полный подписанный комплект из одной успешной сборки и выполните [проверку подписи, build provenance и SHA-256](RELEASE_VERIFICATION.md) до распаковки или запуска содержимого. Для offline deployment сначала проверьте комплект на доверенной машине, затем перенесите его и проверьте сохранённый удостоверенный SHA256SUMS. Сверяйте архивы и их config/layer digests по инструкции. Docker local image ID зависит от хранилища и не заменяет registry manifest digest.

Исторический RC5 выпущен до введения signing contract Stable. Для него сохраните ранее проверенные контрольные суммы и identities.

```sh
sha256sum -c SHA256SUMS
: "${gce_version:?set gce_version to the exact release tag}"
docker image load -i "gocloudengine-$gce_version-linux-amd64-image.tar.gz"
docker image inspect --format '{{.Id}}' "gocloudengine:$gce_version"
tar -xzf "gocloudengine-$gce_version-linux-amd64-install.tar.gz"
cd gocloudengine
```

В env-файле задайте `VERSION` по версии выбранной сборки и `APP_IMAGE` по тегу загруженного архива. Для опубликованной сборки можно указать в `APP_IMAGE` ссылку на манифест Linux amd64 с digest и загрузить его через `docker pull --platform linux/amd64`.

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

4. Создайте первый аккаунт через stdin, назначьте администратора, войдите через HTTPS, смените временный пароль и подключите TOTP. Проверьте, что публичный `/metrics` возвращает 404. Используйте адрес своего пользователя и публичный URL.

   ```bash
   read -rs -p 'Временный пароль: ' new_password
   printf '\n'
   printf '%s\n' "$new_password" | gce exec -T app /app user create --email operator@example.org --password-stdin
   unset new_password
   gce exec -T app /app user status
   gce exec -T app /app user promote-admin --email operator@example.org
   ```

5. Проверьте rollout A02 на изолированной установке с сопоставимым диском. Измерьте бюджет журнала, укажите его в `UPLOAD_JOURNAL_MAX_BYTES`, включите `UPLOAD_ROLLOUT_ENABLED=true`, пересоздайте `app` и проверьте возобновление загрузки и SHA-256 скачанного файла. [Rollout A02](A02_STAGE7.md) · [Параметры загрузок](BETA7_LARGE_FILES.md)

Для переезда существующих данных используйте согласованную offline-копию и отдельную цель. [Обновление и восстановление](UPGRADE.md)

## Администрирование

В меню **Administration** доступны **Overview**, **Users**, **Storage**, **Security** и **Audit log**. Роль `admin` открывает эти страницы и операции управления аккаунтами. Доступ к файлам определяется владельцем. Роль `user` даёт обычный доступ к своим файлам и настройкам. Для чтения административных страниц достаточно действующей сессии `admin`. Для создания обычного пользователя нужен текущий пароль администратора. Если у администратора включён TOTP, также нужен свежий код. Создание другого администратора и остальные изменения через панель всегда требуют пароля и свежего кода TOTP. После использованного кода дождитесь следующего кода в приложении.

В **Overview** отображаются runtime metrics приложения и пула PostgreSQL. Если эффективная CPU capacity доступна, загрузка рассчитывается относительно неё. Иначе при наличии счётчика CPU загрузка подписана как относительная к одному логическому CPU и может превышать 100%. Без доступных показаний интерфейс выводит **Unknown**. Квота CPU отображается отдельно.

В **Account Settings** пользователь может сменить постоянный пароль, введя текущий пароль и свежий код TOTP, если второй фактор включён. Успешная смена сохраняет TOTP, отзывает все сессии аккаунта и записывает `change_password` в аудит. Для продолжения нужно снова войти.

Создание аккаунта через CLI или панель и сброс пароля назначают временный пароль. Передайте его пользователю по защищённому каналу. Сессия появляется после выбора отличающегося постоянного пароля и ввода свежего кода, если TOTP уже подключён. Сброс отзывает все сессии и сохраняет действующий фактор и защиту от повтора.

В чистом OCI проекте `/setup` создаёт первого администратора с постоянным паролем. Для существующей установки проверьте `gce exec -T app /app user status`. `gce exec -T app /app user promote-admin --email operator@example.org` назначает первый активный `admin` из имеющихся незаблокированных аккаунтов и отзывает его сессии. Последующие назначения выполняются в панели.

Для восстановления TOTP единственного активного администратора выполните из локального Linux TTY `gce exec app /app user recover-admin-totp --email operator@example.org`. Для установки из бинарника используйте `app user recover-admin-totp --email operator@example.org` с конфигурацией этой установки. Введите текущий пароль, добавьте показанный секрет в аутентификатор и введите код с нового устройства. До успешного подтверждения действует прежний фактор. После замены войдите снова.

В панели лимит **0** означает ноль байт, **Unlimited** сохраняет системные лимиты загрузки. Установить эти значения через CLI можно командами `user set-quota --quota-bytes 0` и `user set-quota --unlimited`, указав `--email`. При `user create` пропуск лимита и `--quota-bytes 0` применяют значение `DEFAULT_QUOTA_BYTES`, где `0` означает Unlimited. Конечная квота покрывает файлы в корзине и активные резервы загрузок.

`AUDIT_RETENTION` по умолчанию равен `2160h` (90 суток). Задайте положительную длительность, например `720h`, в `.env.prod`, `.env.lightweight`, `.env` dev/OCI или в окружении бинарника, затем пересоздайте `app`. Janitor удаляет просроченные события порциями. [Аудит и правила квот](RC3_DESIGN.md#аудит-и-эксплуатационная-статистика)
