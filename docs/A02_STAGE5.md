# A02, этап 5: изолированные T2 и T3

Этап 4 уже находился в коммите `d18c114`, рабочее дерево перед началом было чистым. Добавлен явно вызываемый `internal/upload.Finalizer`; production handlers и `Receiver.StageHTTP` его не вызывают. StageHTTP по-прежнему возвращает только pending operation и метаданные записанного объекта. Этапы 6–7 и весь A02 этим изменением не завершены.

## Финализация

`NewFinalizer` требует явные `MaxUploadBytes`, `FinalizeTimeout`, `ResolutionTimeout`; production defaults и новая конфигурация не вводятся. Вызывать Finalize можно только после завершённой записи единственной попытки PutUpload, передавая owner/operation ID и вычисленные метаданные. Finalizer не принимает storage key от вызывающего и не имеет методов записи/удаления storage.

1. Короткая предварительная транзакция под users → upload_operations получает неизменяемый intent. Терминальный результат возвращается без повторного чтения blob. Удалённый committed file даёт not-found без восстановления.
2. Для pending вне SQL locks проверяется фактический объект: размер, SHA-256 всего содержимого, MIME первых 512 bytes (пустой объект — application/octet-stream). Метаданные сравниваются с переданным результатом staging. Объект должен оставаться неизменяемым согласно контракту этапа 3.
3. T2 использует READ COMMITTED на primary, users → upload_operations. После ожидания locks повторно проверяются state и expires_at отдельным clock_timestamp(), размер/hash/MIME, актуальная квота с учётом trash и доступность folder. Стабильные file ID/key/owner берутся из intent. INSERT files и UPDATE pending → committed выполняются атомарно; UPDATE снова проверяет expires_at > clock_timestamp(). Ошибка или ноль строк откатывают весь INSERT.
4. Успешный повтор возвращает тот же file. Aborted не допускает INSERT; soft-delete и purge не отменяют исторический committed и не воскрешают файл.

FinalizeTimeout ограничивает весь вызов до resolution, включая ожидания locks и повторное чтение объекта. Это дополнительный линейный проход по blob без удержания SQL locks. Перед rollout нужно измерить throughput хранилища и согласовать этот бюджет с FinalizeMargin этапа 4 и неизменяемым D_operation. Бюджет не продлевает expires_at. Контекст проверяется между чтениями; принудительное прерывание зависшего filesystem syscall и power-loss durability остаются ограничениями storage/A13.

## Resolution и Cancel

Любая ошибка финализации, в том числе COMMIT, использует T3, без прямого удаления blob. Контекст T3 создан через WithoutCancel с отдельным конечным ResolutionTimeout, сохраняет context values (включая request ID). UploadOperations.WithResolutionTx получает отдельный lease соединения из primary pool и начинает новую READ COMMITTED транзакцию. Проверка pg_is_in_recovery() запрещает использовать standby. Конфигурация pool по-прежнему должна указывать primary; автоматического failover/routing нет.

Тот же users → upload_operations порядок заставляет resolver ждать живую T2. После locks pending переводится в aborted; committed возвращается с существующим файлом либо историческим результатом без файла; aborted остаётся терминальным. Несогласованная pending с files reference по operation ID, file ID или key отклоняется. Aborted доступен вызывающему как подтверждённый исход только после успешного COMMIT T3.

`Completion.State == ""` означает unknown для вызывающего; это не состояние SQL. При любой ошибке T3 (включая потерю ответа собственного COMMIT) не возвращается неподтверждённый aborted. Повторить разрешение можно явным Resolve в новом бюджете. Автоматических бесконечных retries и фонового worker нет. COMMIT T2 с потерянным ответом восстанавливается как committed; request cancellation не лишает T3 своего бюджета.

Finalizer никогда не удаляет bytes, в том числе после подтверждённого aborted. Отдельный существующий `maintenance.UploadCleanup.Cleanup` при явном вызове **снова** подтверждает aborted и отсутствие всех files references свежей транзакцией primary до удаления. Ошибка/неизвестный COMMIT этой проверки запрещает удаление. Защита destructive fsck и отключение возрастного CleanupTemp сохранены. Планирование cleanup, late-writer rechecks и crash recovery относятся к этапу 6.

## Проверки и границы fault injection

`test/integration/upload_finalize_test.go` использует настоящую PostgreSQL и Local storage: rollback до COMMIT, настоящий COMMIT с искусственным EOF на границе executor, timeout с rollback и с committed, недоступный resolver, неизвестный COMMIT отмены, ожидание живой T2 с commit/rollback, timeout resolver, abort-first, concurrent finalize и replay после soft-delete/purge. Проверяются SQL state/идентичность/size/hash/MIME и bytes blob; explicit cleanup разрешён только после свежего подтверждения aborted. Барьеры синхронизируют фазы; pg_stat_activity/pg_blocking_pids доказывают ожидания SQL locks. Expiry проверяется при ожидании users и после INSERT перед условным UPDATE; время берётся из PostgreSQL. Конкурирующий legacy upload занимает квоту, обычный DeleteFolder удаляет folder между preflight и T2.

`test/integration/upload_commit_wire_test.go` отдельно проверяет **transport-level** EOF: test-only net.Conn над pgwire принимает настоящие серверные COMMIT/ReadyForQuery, затем закрывает сокет, не передавая ответ pgx. Обычный executor получает реальную ошибку драйвера, T3 открывает новое соединение. Проверяются и потерянный COMMIT T2 с восстановлением committed, и потерянный COMMIT Cancel с unknown до следующего Resolve. Это отличается от executor fault injection; тест использует simple-query/без TLS в одноразовой PostgreSQL 17. Он не моделирует все сетевые топологии, failover, TLS и последствия аварийного выключения машины.

Unit tests проверяют независимость T3 от отменённого request, конечность бюджета, сохранение context values и unknown при недоступной БД. Новый протокол остаётся изолированным до общей приёмки этапа 7.
