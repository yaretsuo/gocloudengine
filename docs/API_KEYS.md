# Персональные API-ключи

В **Настройки → API-ключи → Создать ключ** укажите название, срок (7, 30, 90, 180 или 365 дней) и минимальные права для одного приложения. Подтвердите текущим паролем и новым кодом TOTP, если включена двухфакторная аутентификация. Код, использованный для входа, повторно не принимается.

Сохраните секрет в менеджере паролей до закрытия окна или смены вкладки. Интерфейс показывает его один раз. При потере ответа проверьте список, отзовите ключ с данным названием и создайте новый. Для плановой ротации сначала проверьте новый ключ, завершите передачи со старым, затем отзовите старый. При утечке отзовите немедленно.

Ключ действует во всём хранилище владельца. Ограничения на одну папку нет. Включайте Delete только для приложений, которым доверяете безвозвратное удаление. Для передачи используйте HTTPS с проверкой сертификата. Передавайте одно поле `Authorization: Bearer <ключ>`. Не помещайте ключ в URL, аргументы процесса, журналы, репозиторий или cookie. Отключите трассировку команд и логирование заголовков на прокси.

## Перед запуском скрипта

Создайте отдельный ключ для каждого клиента. Для отправки новых файлов достаточно Upload. Для проверки имени добавьте Read. Для замены существующего файла потребуются Upload, Read и Write. Сохраните UUID незавершённой загрузки вместе с идентификатором используемого ключа. Другой ключ того же владельца не сможет продолжить эту передачу.

Ограничьте параллелизм всех клиентов одного владельца четырьмя скачиваниями суммарно. При 429 выдержите паузу из `Retry-After`. При потере ответа на обычный `POST /files` проверьте результат перед повтором, иначе может появиться вторая копия. Для автоматических повторов используйте пример возобновляемой загрузки ниже.

## curl

Пример для Bash. Замените адрес и подготовьте файл `report.txt`. Для первого запроса нужен Read, для второго достаточно Upload. Ключ вводится без эха, заголовок передаётся через stdin.

```bash
set +x
base=https://cloud.example.org/api/v1
read -rsp 'API key: ' gce_key
printf '\n'
gce() {
    printf 'Authorization: Bearer %s\n' "$gce_key" |
        curl -q --fail-with-body --silent --show-error --header @- "$@"
}
gce "$base/files"
gce --form 'file=@report.txt' "$base/files"
unset gce_key
```

## Python 3 и возобновляемая загрузка

Достаточно Upload. Укажите адрес без пути. Запустите `python3 upload.py report.txt`. При обрыве повторите запуск с тем же неизменённым файлом, адресом и ключом. Скрипт хранит рядом с файлом только UUID запроса. Для одной передачи запускайте один процесс. Если такое имя уже занято, сервер подберёт свободное имя для новой копии.

```python
import getpass
import http.client
import json
import sys
import time
import uuid
from pathlib import Path

host = "cloud.example.org"
key = getpass.getpass("API key: ")
file = Path(sys.argv[1])
state = file.with_name(file.name + ".request-id")
if not state.exists():
    state.write_text(str(uuid.uuid4()), encoding="ascii")


def call(method, suffix, body=None):
    headers = {"Authorization": "Bearer " + key}
    if isinstance(body, dict):
        headers["Content-Type"] = "application/json"
        body = json.dumps(body).encode()
    elif body is not None:
        headers["Content-Type"] = "application/octet-stream"
    conn = http.client.HTTPSConnection(host, timeout=300)
    try:
        conn.request(method, "/api/v1/upload-sessions" + suffix, body, headers)
        res = conn.getresponse()
        data = res.read()
        if res.status == 429:
            raise SystemExit("Retry after " + res.getheader("Retry-After", "1") + " s")
        if res.status not in (200, 201, 202):
            raise SystemExit(f"HTTP {res.status}")
        return json.loads(data)
    finally:
        conn.close()


s = call("POST", "", dict(name=file.name, size=file.stat().st_size,
                          request_id=state.read_text(encoding="ascii").strip()))
path = "/" + s["id"]
with file.open("rb") as src:
    while s["state"] == "pending" and s["confirmed_bytes"] < s["size"]:
        offset = s["confirmed_bytes"]
        src.seek(offset)
        chunk = src.read(min(s["chunk_bytes"], s["size"] - offset))
        if not chunk:
            raise SystemExit("File changed")
        s = call("PUT", f"{path}/parts/{offset}", chunk)

if s["state"] == "ready":
    s = call("POST", path + "/finalize")
while s["state"] == "verifying":
    time.sleep(1)
    s = call("GET", path)
if s["state"] != "committed":
    raise SystemExit(s.get("failure_code") or s.get("finalize_error") or s["state"])
print(s["file_id"])
state.unlink()
```

После `expired` или `aborted` начните новую передачу с новым UUID. Если изменили локальный файл, отмените прежнюю сессию и удалите локальный файл `.request-id`. Для независимой проверки префикса и параметров протокола см. [возобновляемые загрузки](CHUNKED_UPLOAD_DESIGN.md).

## Матрица доступа

Все пути относительно `/api/v1`. При нескольких правах требуются все. Не перечисленные операции закрыты для ключей, в том числе для ключей администратора.

| Права | Метод и путь |
| --- | --- |
| Upload | `GET /files/upload-limits`, `POST /files` |
| Upload | `GET` и `POST /upload-sessions`, `GET /upload-sessions/requests/{id}`, `GET` и `DELETE /upload-sessions/{id}` |
| Upload | `PUT /upload-sessions/{id}/parts/{offset}`, `POST /upload-sessions/{id}/finalize` |
| Upload + Read | Создание сессии с `check_name=true` |
| Upload + Read + Write | Замена через `replace_file_id` и `expected_generation` |
| Read | `GET` для `/files`, `/files/{id}`, `/folders`, `/folders/{id}`, `/folders/{id}/path`, `/search`, `/starred`, `/trash`, `/trash/purge-status`, `/files/{id}/versions` |
| Read | `GET` и `HEAD` для `/files/{id}/content` и `/files/{id}/versions/{vid}/content` |
| Write | `POST /folders`, `PATCH` для `/files/{id}`, `/folders/{id}`, `/starred`. Без Read изменение файла или папки возвращает 204 |
| Read + Write | `POST /files/{id}/copy`, `POST /files/{id}/versions/{vid}/restore`, `POST /trash/{kind}/{id}/restore` |
| Delete | `DELETE /files/{id}`, `DELETE /folders/{id}`, `DELETE /files/{id}/versions/{vid}`, `POST /trash/purge` |

Без Read ответ на успешную загрузку через `POST /files` содержит только `id`. Итоговое имя может отличаться от переданного при совпадении имён.

Ключ видит только собственные сессии загрузок. Отмена своей передачи входит в Upload. Файлы после публикации доступны по обычным правам к хранилищу владельца. UUID операций над версиями привязан к ключу. Полная очистка корзины, создание ссылок, выдача билетов, медиадоступ, авторизация, профиль, управление ключами и администрирование закрыты.

## Жизненный цикл и ограничения

- Управление доступно только с пользовательской сессией через `GET` и `POST /me/api-keys`, `DELETE /me/api-keys/{id}`. Создание принимает уникальный UUID `request_id`, `name` до 80 символов, `expires_in_days`, массив `permissions` (upload, read, write, delete), `current_password` и при необходимости `totp_code`. Секрет есть только в ответе 201. В списке до 100 записей, активные первыми. Последнее использование обновляется с интервалом до пяти минут.
- До 20 активных ключей. Создание ограничено отдельно по IP и аккаунту до пяти попыток в минуту. На процесс действуют лимиты запросов по IP, ключу и владельцу соответственно 40, 10 и 20 в секунду с начальным запасом 80, 20 и 40. Для скачивания текущих файлов и версий по API-ключам доступно до 4 одновременных запросов на владельца и до 32 на процесс. Действуют общие квоты хранилища, ограничения параллельных передач, дисковые резервы и учёт версий.
- 401 означает недействительный ключ, 403 — нарушение матрицы прав, 404 — объект отсутствует или недоступен, 409 — конфликт, 413 — размер или квота, 429 — дождитесь `Retry-After`. При 503 проверьте результат записи до повтора.
- Формат `gce_pat_v1_<32 hex>.<43 base64url>` включает публичный UUID и 32 случайных байта. Из секретных данных в БД хранится только хеш SHA-256 с разделением домена. При каждом запросе сервер проверяет состояние ключа и аккаунта на primary. Аудит содержит идентификаторы и маску Upload=1, Read=2, Write=4, Delete=8. Секрет и его хеш в аудит не попадают.
- Отзыв и запись сериализуются блокировкой владельца. После фиксации отзыва новые запросы отклоняются. Уже начатое чтение может завершиться. Отзыв отменяет незаконченные передачи ключа, возвращает квоту и оставляет удаление байтов штатной очистке. Фоновая финализация проверяет исходный ключ в транзакции.
- Выход из отдельного сеанса сохраняет ключи. Смена пароля, TOTP, блокировка и смена версии безопасности аннулируют их. Удаление аккаунта удаляет ключи. Оба штатных restore удаляют восстановленные ключи, даже если на момент копирования они были действующими. После восстановления выдайте новые ключи. Храните резервные копии как конфиденциальные данные.
