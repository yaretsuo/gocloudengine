# Инструкция для OpenCode / DeepSeek --- GoCloudEngine

Ты работаешь с существующим проектом GoCloudEngine. Это не
greenfield-разработка.

## Стартовый контекст

Ожидаемая точка: - repo: `~/projects/gocloudengine` - branch:
`feature/beta7-design` - HEAD:
`e54090df2e4d1a17e784dbcd37e8f6f8e0d02e73` - commit:
`fix(beta7): address manual acceptance findings`

Перед любым действием выполни read-only проверки:

``` bash
git status --short
git branch --show-current
git rev-parse HEAD
git log -5 --oneline
```

Если ветка/HEAD отличаются или дерево dirty, не исправляй состояние
автоматически. Покажи расхождение и спроси пользователя.

## Прочитай перед работой

-   `AGENTS.md` (если есть)
-   `README.md`
-   `docs/ROADMAP_1.0.md`
-   `IMPROVEMENT_PLAN.md`
-   `B1_IMPLEMENTATION.md`
-   `A02_DESIGN.md`
-   этот `HANDOFF.md`
-   этот `RC1_CHECKLIST.md`

Проверь реальные пути файлов; не предполагай, что handoff-файлы уже
находятся в корне репозитория.

## Что уже сделано

Beta 1--7 отмечены в пользовательском отчёте как готовые локально.
Последняя точка Beta 7 --- `e54090d`. Beta 7 исправила Login/TOTP UI,
большие загрузки и Transfers, корзину, конфликт имён и поиск. В
пользовательском отчёте указаны успешные PostgreSQL 16/17,
Chromium/Firefox, Go race/vet/lint, JS tests, security gates и Compose
smoke tests. Не выдавай эти отчётные результаты за тесты, которые ты сам
запускал.

Следующий этап по roadmap --- RC1 Stability & Final Acceptance, но не
начинай его до явного согласования.

## Критические инженерные ограничения

1.  Не менять production cloud, реальные пользовательские файлы,
    secrets, backups или Docker volumes без отдельного явного
    разрешения.
2.  Не выполнять push, merge, force push, reset, clean или rebase.
3.  Не выполнять destructive tests вне изолированных тестовых данных.
4.  Не повышать upload size, staging, quota или
    `UPLOAD_JOURNAL_MAX_BYTES` без расчёта и измерений.
5.  Не перезаписывать существующие blobs.
6.  Не удалять и не переименовывать старые дубликаты файлов
    автоматически.
7.  Не удалять blobs/DB rows в обход штатного janitor/purge/A02
    protocol.
8.  Не делать автоматический retry upload при неизвестном исходе.
9.  Не ослаблять owner isolation, locking, tombstones, idempotency или
    recovery guarantees.
10. Не заявлять PASS, если тест не запускался или завершился с ошибкой.

## A02 --- особо важные правила

-   Стабильные operation ID, file ID и storage key.
-   Admission подтверждается до записи bytes.
-   При неизвестном COMMIT исход разрешается чтением с primary по тому
    же operation ID.
-   Пока состояние pending не подтверждено, Put запрещён.
-   `unknown` --- локальное состояние знания процесса, не DB state.
-   `committed` и `aborted` взаимоисключающие терминальные состояния.
-   Удаление blob допустимо только после подтверждённого `aborted`.
-   Неизвестная/несогласованная операция не должна автоматически
    удаляться.
-   `aborted` tombstones сохраняются, поздний writer не должен
    воскресить операцию.
-   Storage publication должен запрещать overwrite существующего final
    key.
-   Destructive fsck и age-only temp cleanup не должны обходить
    протокол.
-   Смешанный rollout со старыми writers/maintenance может нарушить
    гарантии; не предлагай его без переходного протокола.

## B1 --- HTTP и migrations

Сохраняй A05/A17 guarantees: - JSON read deadline и body size cap. -
Download GET/HEAD/Range semantics, hard и idle budgets. - Request
cancellation/deadline не маскируются как internal error. - Не логировать
access tokens; логировать только проверенную identity. - Migration
advisory lock на выделенной закреплённой DB session/pool. - Не закрывать
caller-owned DB pool из Migrate.Close(). - После migration SQL failure
проверять dirty migration state.

## Режим работы

-   Сначала краткий план и список файлов.
-   Предпочитай минимальные, локальные изменения.
-   Не переписывай архитектуру ради косметики.
-   Перед редактированием проверь существующие contracts, migrations и
    tests.
-   Для каждой правки добавь/обнови регрессионный тест.
-   Запускай узкие тесты, затем расширяй набор только по необходимости.
-   После работы покажи `git diff --stat`, ключевые изменения, точные
    команды тестов и их реальные результаты.
-   Не создавай коммит без явного согласования, если пользователь не
    поручил это прямо.

## Первая задача

Выполни только read-only preflight: 1. Подтверди branch/HEAD/status. 2.
Найди и прочитай проектные инструкции и roadmap. 3. Проверь наличие и
контрольные суммы backup bundle/archive. 4. Уточни, обновлено ли
локальное dev-облако до `e54090d`, и какая schema version реально
активна. 5. Проверь GitHub CI статус, если доступен и пользователь
разрешил внешний доступ. 6. Составь список неизвестных фактов и
безопасный план закрытия Beta 7 / подготовки RC1.

Не меняй файлы, БД, контейнеры или volumes во время preflight.
