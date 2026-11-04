# A02, этап 4: изолированный admission и HTTP budgets

Реализован только строительный блок `internal/upload.Receiver.StageHTTP`. Он не зарегистрирован в router, не вызывается из cmd/app, не создаёт files и не переводит pending в committed/aborted. Результат `StagedUpload` — только записанные bytes и вычисленные метаданные для будущего этапа 5. Это не успешное завершение публичной загрузки.

## T1 и единственный writer

После ограниченного по времени multipart parsing генерируются один operation ID, один file ID и один storage key. T1 под users lock проверяет папку и предварительную квоту, создаёт pending через существующий READ COMMITTED protocol. После T1 всегда выполняется новая подтверждающая транзакция на переданном primary pool. Она берёт users → upload_operations, проверяет pending/expiry/папку, получает актуальное оставшееся время и hint свободных bytes по clock_timestamp(), затем должна успешно завершить COMMIT.

При ошибке T1 выполняется один bounded confirmation с тем же operation ID и независимым от отмены admission context, ограниченным resolution budget и неизменяемым request hard deadline. Повторного INSERT нет. Отсутствие строки, timeout старой транзакции, недоступная БД, terminal state или потерянный ответ confirmation запрещают PutUpload. Неизвестный результат не объявляется rollback. При подтверждённой pending и живом request запись разрешена, даже если ответ COMMIT T1 был потерян.

Идентификаторы не принимаются от HTTP-клиента; API возобновления по operation ID отсутствует. Receiver не повторяет PutUpload при ошибке, не делает takeover и не продлевает expiry. Новый независимый HTTP-вызов создаёт новые IDs; клиентская идемпотентность не реализована. Не вызывать низкоуровневый PutUpload повторно вручную для той же операции. Межпроцессная передача writer/resume остаётся за границами этого этапа.

## Настройка времени

`upload.Policy` задаётся явно или через опциональный `LoadPolicyFromEnv`. Production config loader эту функцию пока не вызывает. Значения ниже — исходный профиль для проверки на стенде, а не основание обещать такую скорость/длительность на любой инфраструктуре.

| Переменная | Исходное значение | Назначение |
|---|---|---|
| MAX_UPLOAD_BYTES | 1073741824 | B, максимум bytes файла |
| UPLOAD_MIN_BYTES_PER_SECOND | 131072 | R_min = 128 KiB/s, минимальная поддерживаемая средняя скорость для максимального файла |
| UPLOAD_ALLOWED_PAUSES | 2m | Общий запас на pauses в hard budget; не продлевается на каждый byte |
| UPLOAD_IDLE_TIMEOUT | 1m | Максимум ожидания bytes в одном сетевом Read |
| UPLOAD_PUBLISH_MARGIN | 2m | Резерв на storage publish |
| UPLOAD_FINALIZE_MARGIN | 15s | Резерв для будущей финализации, основан на текущем SQL tx timeout |
| UPLOAD_SAFETY_MARGIN | 1m | Резерв вариаций времени/нагрузки |
| UPLOAD_ADMISSION_TIMEOUT | 10s | Общий бюджет Create + обычного Confirm, отдельно от body streaming |
| UPLOAD_RESOLUTION_TIMEOUT | 5s | Верхняя граница свежего подтверждения после ошибки T1 |

Operation budget = ceil(B × 1s / R_min) + pauses + publish + finalize + safety. При исходном профиле это 8507 секунд (2 ч 21 мин 47 с); только bytes требуют 8192 секунды. Parsing budget = ceil(4 MiB × 1s / R_min) + pauses = 152 секунды. Общий request hard budget = parsing + admission + operation + resolution = 8674 секунды. Переполнения int64/time.Duration и некорректные значения отклоняются. Деление для времени вычисляется точно с округлением вверх.

Проверки progress используют idle deadline, hard deadline остаётся фиксированным. R_min задаёт допустимую длительность максимального файла, не мгновенную скорость каждого отдельного Read; маленький файл может использовать оставшийся общий бюджет. Запас pauses входит в конечный бюджет целиком, не является бесконечно возобновляемым lease. До включения в production нужны load/slow-link измерения, согласование с ingress/client timeouts и resource budgets A04.

## Фактическое прерывание Read

Receiver устанавливает read deadline через http.ResponseController до MultipartReader/NextPart. Если ResponseWriter не поддерживает этот механизм, admission не начинается. Для каждого чтения deadline равен min(неизменяемый hard deadline фазы, now+idle); отмена request активно переводит сетевой deadline в прошлое через context.AfterFunc. Отдельный context без сетевого deadline не считается защитой.

Parsing ограничен до T1. Во время bounded admission read deadline заменяется на исходный общий request hard deadline: ожидание SQL не является ожиданием bytes. Idle/parsing timer не остаётся вооружённым и не может необратимо закрыть HTTP/2 body pipe при допустимой задержке БД. SQL timeout и bounded resolution действуют независимо. После confirmation budget для data вычисляется из оставшегося времени PostgreSQL с консервативным вычитанием всего confirmation round trip и резервов publish/finalize/safety; data deadline устанавливается сразу, до следующего Read. Абсолютный request deadline не меняется. Buffered body reads также проверяют context фазы. Hash/MIME вычисляются во время записи; блокирующего Peek между confirmation и PutUpload нет. Oversize reader возвращает ошибку вместо искусственного EOF, не позволяя опубликовать усечённый файл как успешный.

При raw body EOF read deadline снимается: HTTP/1 может уже начать background disconnect read, который нельзя прервать таймером завершённой загрузки. После этого ни смена фазы, ни cancellation callback, ни Close не выставляют новый read deadline. Close идемпотентен, останавливает cancellation callback и устанавливает прошедший deadline только для незавершённого тела, чтобы не зависнуть на дочитывании multipart. Отмена внутреннего context после успешного EOF не отменяет исходный request.Context() до завершения handler. Изолированный receiver закрывает HTTP/1 connection (без keep-alive); это локальная политика нового building block, существующий production upload не менялся. HTTP request headers до входа в handler по-прежнему должны ограничиваться ReadHeaderTimeout сервера.

Это гарантирует конечное сетевое чтение при исправном net/http deadline implementation; не позволяет принудительно прервать зависший filesystem syscall. PutUpload получает publish context и проверяет его до публикации. Power-loss durability и аппаратные зависания не закрываются этим этапом.

## Сохранённые ограничения

Нет финальной проверки/резервирования quota; available bytes — hint, T2 ещё необходима. При ошибке чтения/admission/storage возможна pending запись или orphan blob. Receiver не удаляет final, не вызывает Abort/Finalize и не добавляет worker, scheduler, backoff или metrics. Предохранители fsck и CleanupTemp остаются обязательными. Включение нового path в production и выдача клиенту обычного «upload completed» пока запрещены.
