# CI runner recovery — 2026-11-11

PR в `fix/ci-playwright-apt` показал два отказа на GitHub-hosted Ubuntu 24.04:

- Chromium: `install-deps chromium` вошёл в APT, Azure mirror перестал отвечать,
  APT начал использовать `archive.ubuntu.com`, но команда не завершилась до
  8-минутного timeout шага. Fallback после ненулевого exit не выполнялся.
- PostgreSQL 16: после установки pinned Docker packages `systemctl restart
  containerd.service docker.service` вернул ошибку. Предоставленный лог не содержит
  `systemctl status` или `journalctl`; причина отказа daemon **не установлена**.
  PostgreSQL 17 и другие Docker jobs в том run прошли. Повтор restart сам по себе
  не является исправлением, поэтому его не добавляли.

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

## Диагностика Docker restart

`scripts/ci/setup_docker.py` при неуспешном restart один раз собирает bounded
`systemctl status` и `systemctl show` для containerd/docker/docker.socket,
последние 150 строк `journalctl` по этим units и состояние Docker/containerd
socket paths. Каждый диагностический вызов ограничен 20 секундами; их ошибки
не скрывают исходный failure. Вывод попадает в `artifacts/docker/setup.log`,
который workflow загружает при failed job. Pinned Docker versions, Signed-By,
`docker_guard.py` и все PostgreSQL 16/17 jobs сохранены. Пока не получен новый
daemon journal, Docker PG16 остаётся **открытым инцидентом**, а не PASS.

## Локальные проверки и пределы

На текущей ветке: Python CI regression suite **35/35 PASS**; Python syntax,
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

## Повторный запуск на GitHub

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
