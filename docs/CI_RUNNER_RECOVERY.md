# CI runner recovery — 2026-11-11

## Подтверждённый Docker startup failure в release `v0.1.0-beta.2`

Лог release workflow подтверждает порядок событий: Docker 29.9.3 установился,
`dockerd` завершил инициализацию и открыл `/run/docker.sock`; затем вызов
`systemctl restart containerd.service docker.service` остановил containerd.
Docker потерял соединение с ним и завершился, а systemd сообщил
`docker.service: start-limit-hit`. Это гонка в orchestration служб после APT,
а не доказательство ошибки установленной версии Docker. Стандартный
[`docker.service`](https://github.com/moby/moby/blob/master/contrib/init/systemd/docker.service)
зависит от `docker.socket`, запускается после `containerd.service`, допускает
автоперезапуск и ограничивает число стартов. GitHub документирует systemd на
[Ubuntu 24.04 runner](https://github.com/actions/runner-images/blob/main/images/ubuntu/Ubuntu2404-Readme.md);
[`reset-failed`](https://www.freedesktop.org/software/systemd/man/262/systemctl.html)
сбрасывает счётчик start limit после ошибки.

`setup_docker.py` теперь даёт APT завершить установку, затем до любых ручных
перезапусков опрашивает локальный Docker API через `/usr/bin/docker info` и
сверяет версию daemon с lock. Если API готов на 29.9.3, работающие службы не
трогаются. Если API не готов или daemon остаётся на старой версии, скрипт
останавливает `docker.socket`, затем `docker.service`, перезапускает только
`containerd.service`, сбрасывает failed/start-limit состояние Docker units,
запускает socket и service по очереди и повторно проверяет API. Оба ожидания
ограничены восемью попытками с интервалом 2 секунды и timeout 5 секунд на
запрос. Отказ любой операции или отсутствие нужного ответа API сохраняет
fail-closed результат и bounded `systemctl`/`journalctl`/socket диагностику в
`artifacts/docker/setup.log`. Проверки точных package, client/server и plugin
версий, Docker signing key и security guard не менялись.

Локально: Python CI suite **39/39 PASS**, `python3 -m py_compile scripts/ci/*.py`,
YAML parse, `bash -n` для 45 run blocks, `.tools/actionlint` и
`git diff --check` — **PASS**. Mock-тесты проверяют готовый
daemon без остановки, поздний автозапуск после APT, точный порядок recovery,
старую версию daemon, отказ restart и отсутствие API после start. Реальный
systemd/Docker startup на GitHub runner пока не запускался для новой ветки.

После разрешённого commit/push нужен новый PR CI на SHA исправления: проверить
PostgreSQL 16/17, Chromium и container job. Отдельно запустить security audit
на том же SHA, затем изучить
`artifacts/docker/setup.log` при любом Docker failure. Release workflow не
запускался; оба релизных тега не менялись этим исправлением.

```bash
gh run list --workflow ci.yml --branch fix/ci-docker-startup --event pull_request --limit 5
gh run watch <new-run-id> --exit-status
gh run view <new-run-id> --log-failed
gh workflow run security.yml --ref fix/ci-docker-startup
gh run list --workflow security.yml --branch fix/ci-docker-startup --limit 5
```

## Предыдущий PR incident в `fix/ci-playwright-apt`

PR в `fix/ci-playwright-apt` показал два отказа на GitHub-hosted Ubuntu 24.04:

- Chromium: `install-deps chromium` вошёл в APT, Azure mirror перестал отвечать,
  APT начал использовать `archive.ubuntu.com`, но команда не завершилась до
  8-минутного timeout шага. Fallback после ненулевого exit не выполнялся.
- PostgreSQL 16: после установки pinned Docker packages `systemctl restart
  containerd.service docker.service` вернул ошибку. Предоставленный лог не содержит
  `systemctl status` или `journalctl`; на тот момент причина отказа daemon не была установлена.
  PostgreSQL 17 и другие Docker jobs в том run прошли. Повтор restart сам по себе
  не являлся исправлением, поэтому его не добавляли. Позднейший release-лог выше
  установил конкретную гонку между Docker и containerd.

## Изменение Chromium job

Перед первым Playwright APT вызовом `scripts/ci/playwright_apt.py` выбирает
`https://archive.ubuntu.com/ubuntu/` в существующем Ubuntu 24.04 source. Для
стандартного runner mirror list удаляется только Azure entry; официальный archive
и security mirror сохраняются. Для direct `ubuntu.sources` заменяется только
точный Azure URI. Скрипт требует `Signed-By` с Ubuntu archive keyring,
ожидаемые URI и наличие официального archive; неизвестная конфигурация завершает
job ошибкой до установки пакетов.
APT продолжает проверять подписанные Release/index и package checksums; отключения
signature checks, `trusted=yes` и новых сторонних repositories нет. APT retries
остаются равны 2, transport timeout — 15 секунд, общий timeout шага — 8 минут.
`install-deps chromium`, `install chromium`, Chromium fixtures и real backend E2E
остаются обязательными. Python/browser lock не менялся. Это устраняет обращение
APT к Azure в ожидаемом runner layout; реальный GitHub прогон нового SHA ещё нужен.

## Предыдущая диагностика Docker restart

`scripts/ci/setup_docker.py` при неуспешном startup/recovery один раз собирает bounded
`systemctl status` и `systemctl show` для containerd/docker/docker.socket,
последние 150 строк `journalctl` по этим units и состояние Docker/containerd
socket paths. Каждый диагностический вызов ограничен 20 секундами; их ошибки
не скрывают исходный failure. Вывод попадает в `artifacts/docker/setup.log`,
который workflow загружает при failed job. Pinned Docker versions, Signed-By,
`docker_guard.py` и все PostgreSQL 16/17 jobs сохранены. Новый release-лог
подтвердил причину; реальный результат исправленной ветки остаётся непроверенным.

## Предыдущие локальные проверки и пределы

На прежней ветке `fix/ci-playwright-apt`: Python CI regression suite **35/35 PASS**; Python syntax,
YAML parse, embedded Bash syntax, `.tools/actionlint` для всех workflows и
`git diff --check` — **PASS**. Mirror selection проверен на временных fixture
для mirror list, direct source, missing official mirror, unsigned source и
unknown mirror. Restart failure проверен mock-тестом: diagnosis вызывается,
исходная ошибка остаётся fatal, environment не экспортируется.

Локальные fixtures не доказывают прохождение реального Ubuntu APT, старт Docker
daemon или Chromium E2E. Нужен новый PR CI run на commit с этими изменениями;
повтор уже упавшего run проверит прежний SHA. После запуска изучить
`artifacts/docker/setup.log` PostgreSQL 16 и все browser/E2E результаты.
Тег `v0.1.0-beta.1` не менялся; release и публикация не выполнялись.

## Предыдущие команды для `fix/ci-playwright-apt`

После разрешённого commit/push в PR новая проверка `pull_request` запускается
автоматически. Для наблюдения и диагностики нового run:

```bash
gh run list --workflow ci.yml --branch fix/ci-playwright-apt --event pull_request --limit 5
gh run watch <new-run-id> --exit-status
gh run view <new-run-id> --log-failed
```

Если **новый** run с исправленным SHA столкнулся с отдельным transient failure,
`gh run rerun <new-run-id> --failed` повторит его failed jobs. Повтор старого
run не подхватит незакоммиченные изменения. `ci.yml` не имеет
`workflow_dispatch`, поэтому `gh workflow run ci.yml --ref ...` не подходит.
