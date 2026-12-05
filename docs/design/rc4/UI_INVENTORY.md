# GoCloudEngine RC4 · Инвентаризация UI

Снимок текущего интерфейса по HTML, CSS, Vanilla JS, Go-маршрутам и исходникам browser acceptance. Обозначения в первом столбце — стабильные ID этого документа. `{id}` обозначает экземпляр объекта, `{scope}` — конкретный экран или шаг, указанный в строке. ID не зависят от подписи и расположения элемента. Для опций селектов ID имеет вид `<ID поля>.<value>` (`default` для пустого value). Клавиатурный эквивалент кнопки использует ID кнопки, самостоятельный жест имеет свой ID.

## Страницы и доступ

| URL | Шаблон и состояние |
| --- | --- |
| `/setup` | `install.html`, первый администратор. GET/POST подключены в OCI при настроенной установке. Пока установка ожидается, GET `/login` перенаправляет сюда с 303. После установки `/setup` возвращает 404. |
| `/login` | `login.html`, ввод учётных данных, обязательная смена временного пароля, TOTP. `?email=` предварительно заполняет Email. |
| `/settings/2fa` | `setup.html`, Account settings и зачисление, замена или отключение TOTP. Нужна активная сессия. |
| `/`, `/files` | `index.html`, корневой каталог My files. JS нормализует `/` в `/files`. |
| `/folders/{uuid}` | Тот же шаблон, независимые списки файлов и папок, серверный путь для хлебных крошек. |
| `/files/{uuid}` | Тот же шаблон, диалог Preview или File details. При прямом входе под ним каталог родителя. |
| `/trash`, `/shares` | Тот же шаблон, Trash и Public links. Search results — состояние над текущим маршрутом. |
| `/admin`, `/admin/users`, `/admin/storage`, `/admin/security`, `/admin/audit` | `admin.html`, соответственно Overview, Users, Storage, Security, Audit log. `?account_id=` на Security выбирает аккаунт, `?operation_id=` и `?account_id=` на Audit log заполняют фильтры. |
| `/s/{token}` | `share-download.html`, имя, размер и загрузка по действующему публичному токену. В браузерной HTML-навигации без Range виден экран загрузки. Явное `?download=1`, прямой клиент и Range получают вложение. Для неизвестного, истёкшего или отозванного токена и недоступного файла возвращается общий 404 `share-unavailable.html`, когда Accept предпочитает HTML. Иначе 404 в JSON. HEAD без HTML-тела. |

HTML-оболочки файлов, настроек и админки публично маршрутизируются. Файловые данные и 2FA API требуют Bearer и действующую сессию, операции с объектами и передачами ограничены владельцем. Административный API подключается при наличии сервиса подтверждений и требует роль `admin`. Клиент проверяет `/api/v1/me`, скрывает данные до проверки, гостя отправляет на вход, обычному пользователю показывает Access denied. Админ-оболочка очищает данные и диалог при потере доступа, скрывает навигацию при отказе. Состояние Checking access… и сбой проверки отражаются в `#admin-access`, при сбое предлагается перезагрузка страницы.

`return` после входа пропускает только маршруты файлового менеджера, настроек и админки, запасной адрес — `/files`. В Security параметр выбранного аккаунта обновляется через `replaceState`. При переходе на вход сохраняется разрешённый pathname. Сессии хранятся в IndexedDB `gce-auth/session`, в localStorage — поколение `gce.session.epoch`. Web Locks координируют refresh между вкладками. Устаревшие запросы и передачи привязаны к поколению. Logout, смена аккаунта и отзыв сессии прекращают использование старого поколения. `/dl/{id}/{ticket}` выдаёт файл нативной загрузке. `/healthz`, `/readyz`, опциональный `/metrics`, API и статические ресурсы — служебные маршруты. Неизвестные маршруты дают JSON 404, кроме отдельного HTML для недоступной публичной ссылки и 404 установки. [router.go](../../../internal/httpapi/router.go), [handler.go](../../../internal/web/handler.go), [install.go](../../../internal/web/install.go), [session.js](../../../internal/web/static/js/session.js).

## Вход, установка, настройки и публичный файл

| ID | Контрол и селектор | Действие, состояние и доступность |
| --- | --- | --- |
| `theme.{scope}` | `#theme-toggle`, кнопка Dark theme | Scope `install`, `login`, `settings`, `files`, `admin`. Переключает `html.dark`, `aria-pressed` и title Switch to light/dark theme. localStorage `theme`, до выбора — системная схема с подпиской на её изменения. Публичные шаблоны применяют тему при загрузке без видимого переключателя. |
| `install.token` | `input[name=token]`, Setup token | Password, required, ровно 64, autocomplete off, `aria-describedby=token-hint`. Сервер проверяет токен хоста. |
| `install.email` | `input[name=email]`, Email | Email, required, максимум 254, autocomplete username. |
| `install.password` | `input[name=password]`, Password | Required, 8–1024, autocomplete new-password. |
| `install.quota` | `input[name=quota_gib]`, Storage quota (GiB) | Целое 1–8589934591, пустое — unlimited, `aria-describedby=quota-hint`. |
| `install.submit` | `form[action="/setup"] [type=submit]`, Create account | Нативный POST, при успехе 303 на `/login`, при ошибке серверный `role=alert`. Лимит POST — 5 запросов с пополнением 1 за 12 с. |
| `login.email` | `#email`, Email | Email, required, autocomplete username. |
| `login.password` | `#password`, Password | Required, autocomplete current-password. |
| `login.new-password` | `#new-password`, New password | От 8, требуется на шаге смены, autocomplete new-password. Сервер требует пароль, отличный от временного. |
| `login.code` | `#totp`, Two-factor code | На шаге второго фактора required, числовая клавиатура, 6 цифр, autocomplete one-time-code, `aria-describedby=login-instructions`. |
| `login.submit` | `#login-submit` | Sign in / Set password and sign in / Verify code. POST auth/login или auth/password/complete. |
| `login.back` | `#login-back`, Back to sign in | С шагов смены и TOTP возвращает ввод credentials, очищает чувствительные поля, фокусирует пароль. |
| `settings.brand` | `.entry-header a.brand[href="/files"]` | GoCloudEngine home, переход в файлы. |
| `settings.back` | `.back-link[href="/files"]`, Back to files | Переход в файлы. |
| `settings.password` | `#setup-form #password`, Password | Required, autocomplete current-password. |
| `settings.current-code` | `#current-totp`, Current authenticator code | 6 цифр, numeric/one-time-code, описан `#current-totp-hint`. Нужен при замене или отключении действующей 2FA. |
| `settings.enroll` | `#setup-form [type=submit]`, Start enrollment | POST auth/otp/setup. Ошибка в `#setup-error`. При успехе открывается `#setup-step` и фокус переходит на код. |
| `settings.disable` | `#disable-otp`, Disable existing 2FA | POST auth/otp/disable, пароль и текущий код. Ошибка в `#setup-error`. Успех завершает сессии и отправляет на вход. |
| `settings.new-code` | `#setup-code`, 6-digit code | Required, 6 цифр, numeric/one-time-code. |
| `settings.verify` | `#setup-confirm [type=submit]`, Verify and enable | POST auth/otp/confirm. Ошибка в `#setup-confirm-error`. Успех завершает сессии, скрывает форму и фокусирует `#setup-success[role=status][tabindex="-1"]`. |
| `settings.sign-in` | `#setup-sign-in`, sign in again | Ссылка из сообщения об успехе. Просит дождаться нового кода, переносит разрешённый admin return. |
| `public.download` | `a[href="?download=1"]`, Download file | Нативная загрузка опубликованного файла. На странице недоступной ссылки действий нет. |

`#login-form` скрывает `#login-credentials` и `#login-help` на шагах смены и TOTP, использует `#password-change-group` и `#totp-group.hidden`. Заголовок `#login-title` меняется с Sign in на Change temporary password или Two-factor authentication, включая переход к коду при смене. Пока идёт запрос, кнопки disabled, поля readOnly. Ошибки в `#login-error[role=alert]`, неверный TOTP фокусируется и выделяется. Запросы входа и завершения смены делят лимит 5 с пополнением 1 за 12 с, операции 2FA используют отдельный лимит такой же ёмкости. `#setup-account[aria-live=polite]` получает email из `/me`. `#qr-container #qr` — PNG 256×256 с alt TOTP QR code, `#secret-value` и `#otpauth-url` — текст для ручного ввода. [шаблоны](../../../internal/web/templates), [app.js](../../../internal/web/static/js/app.js), [theme-init.js](../../../internal/web/static/js/theme-init.js).

## Файловый менеджер

| ID | Контрол и селектор | Действие и состояние |
| --- | --- | --- |
| `files.home` | `#files-home`, GoCloudEngine home | Корень. Модифицированный клик оставляет нативную навигацию ссылки. |
| `files.menu.open` | `#sidebar-toggle`, Open menu | Drawer при ширине <1024 px, `aria-controls=sidebar`, `aria-expanded`. |
| `files.menu.close` | `#sidebar-close`, Close menu | Закрывает drawer. Escape делает то же. |
| `files.menu.backdrop` | `#sidebar-backdrop` | Клик закрывает drawer, `aria-hidden=true`. |
| `files.nav.files` | `[data-catalog-view=files]`, My files | Корень. |
| `files.nav.shares` | `[data-catalog-view=shares]`, Public links | `/shares`. |
| `files.nav.trash` | `[data-catalog-view=trash]`, Trash | `/trash`. |
| `files.nav.admin` | `#admin-link`, Administration | `/admin`, видна после подтверждения роли admin через `/me`. |
| `files.account` | `.account-link[href="/settings/2fa"]` | Account settings, email `#profile-email` с title и декоративный инициал `#profile-initial`. |
| `files.sign-out` | `#sign-out`, Sign out | Завершение сессии, отмена передач, переход на вход. |
| `files.search` | `#global-search`, Search files and folders | Searchbox в `#search-form[role=search]`, до 255 символов, autocomplete off, `aria-keyshortcuts="/"`. trim, debounce 250 мс, Enter ищет сразу, Escape/очистка возвращают предыдущий экран. |
| `files.route.retry` | `#route-retry`, Retry | Повтор чтения метаданных после сбоя, кроме 404. |
| `files.route.home` | `#route-home`, Back to files | Заменяет ошибочный URL на `/files`. |
| `files.crumb.{id}` | `#breadcrumbs button.crumb[data-drop-folder]` | Переход к предку, пустой `data-drop-folder` — корень. Текущая крошка — span с `aria-current=page`. |
| `files.folder.new.sidebar` | `#new-folder` | New folder из поиска, Trash или Public links, показывает каталог и форму. |
| `files.folder.new.directory` | `[data-directory-action=new-folder]` | New folder в каталоге, фокус на поле. |
| `files.folder.name` | `#new-folder-name`, Folder name | Required, autocomplete off, trim, имя каталога. |
| `files.folder.create` | `#new-folder-form [type=submit]`, Create | POST folders с текущим parent_id, обновляет папки и возвращает фокус. |
| `files.folder.cancel` | `#new-folder-cancel`, Cancel | Закрывает и сбрасывает форму. |
| `files.upload.sidebar` | `#upload` | Upload files из поиска, Trash или Public links, возвращает к каталогу и открывает picker. |
| `files.upload.directory` | `[data-directory-action=upload]` | Upload files в текущий каталог. |
| `files.upload.picker` | `#file-input[type=file][multiple]` | Нативный выбор нескольких файлов. Визуально скрыт, `tabindex=-1`, `aria-hidden=true`. При выборе используется назначение, запомненное при открытии. Отмена сбрасывает его. |
| `files.layout` | `#view-toggle`, List view | `aria-pressed`, `#file-browser.view-list`, хранение `gce.directory.layout`. Grid с миниатюрами, list показывает даты. |
| `files.selection.toggle` | `#selection-toggle`, Select items | Видна при наличии карточек или активном режиме, `aria-pressed`. |
| `files.selection.all` | `#select-loaded`, Select loaded | Выбор загруженных карточек. В каталоге действует Ctrl/⌘+A. |
| `files.selection.move` | `#selection-move`, Move | Диалог пакетного перемещения. |
| `files.selection.delete` | `#selection-delete`, Move to Trash | Пакетное удаление в Trash с подтверждением. |
| `files.folder.retry` | `#folder-retry`, Retry folders | Повтор первой страницы папок. |
| `files.file.retry` | `#file-retry`, Retry files | Повтор первой страницы файлов. |
| `files.folder.more` | `#folder-more` | Show more folders / Retry loading more folders. |
| `files.file.more` | `#file-more` | Show more files / Retry loading more files. |
| `files.card.open.{kind}.{id}` | `.file-card[data-id] .card-open` | Папка открывается, файл ведёт к Preview/File details. Имя в title, для image/PDF `aria-label="Preview {name}"`. В режиме выбора `aria-pressed`, клик меняет выбор, Ctrl/⌘+клик включает выбор, Shift выбирает диапазон среди загруженных. |
| `files.card.menu.{kind}.{id}` | `.file-card-actions[data-action=menu]` | Actions for {name}, title More actions, `aria-haspopup=menu`, `aria-controls=file-menu`, `aria-expanded`. |
| `files.menu.download` | `[data-menu-action=download]`, Download | Для файлов выполняет POST files/{id}/download-ticket, затем временная ссылка download на same-origin `/dl/`. |
| `files.menu.share` | `[data-menu-action=share]`, Share | Только файлы, открывает диалог срока действия. |
| `files.menu.rename` | `[data-menu-action=rename]`, Rename | Открывает диалог переименования. F2 открывает его для одного элемента. |
| `files.menu.move` | `[data-menu-action=move]`, Move | Открывает выбор назначения. |
| `files.menu.delete` | `[data-menu-action=delete]`, Delete | Просит подтверждение перемещения в Trash. |
| `files.shortcut.delete` | Delete внутри `#file-browser` | Диалог для выбранных объектов или карточки под фокусом. |
| `files.shortcut.clear-selection` | Escape внутри `#file-browser` | Выход из режима выбора. |
| `files.drag.move.{kind}.{id}` | `.file-card[draggable=true][data-move-kind][data-id]` → `[data-drop-folder]` | Внутренний drag к папке или крошке. Подсветка `.drop-target`, источник `.is-dragging`. |
| `files.drag.upload` | `#drop-zone` → свободная область, папка или крошка | Drop внешних файлов в текущую/целевую папку. `#drop-hint[role=status]` показывает Upload to …, свободная область получает `.upload-current`. |

Навигация Workspace отмечает активный `aria-current=page`. Мобильный `#sidebar` (File manager menu) при открытии получает `role=dialog`, `aria-modal=true`. Основной контент становится inert, фокус в Close menu, Tab удерживается в меню, при закрытии фокус возвращается. Переходы по истории используют pushState/popstate, поиск сохраняется в памяти на запись истории (до 32), возврат из превью восстанавливает текущую выдачу. Прямой вход в файл при закрытии заменяется каталогом родителя или корнем. На чтении маршрута `#route-panel` показывает Loading… и `#route-skeleton[aria-hidden=true]`, блокируются поиск и боковые действия. 404 закрытого/удалённого/чужого объекта показывает This file/folder is unavailable, другие ошибки — Could not open … с Retry, фокус на `#route-message[role=status][tabindex="-1"]`.

Каталог использует `#file-browser`, `#directory-heading`, `#folder-section/#file-section`, `#folder-list/#file-list`, `#folder-count/#file-count`. Папки по 200 (`parent_id`), файлы по 100 (`folder_id`), отдельные cursor/loading/error/abort и дедупликация. Счётчик — число загруженных. При ≥100 объектов список получает `.dense-grid` для `content-visibility`. После пагинации фокус на первой новой карточке, ошибки отдельно в `#folder-feedback/#file-feedback[role=status]`, списки с `aria-busy`. Подтверждённо пустые секции скрываются, `#directory-empty` появляется только после успешного пустого ответа обоих списков. Файлы и папки — карточки/строки, метаданные включают тип, размер файла и дату. В grid JPEG может получить `.file-thumbnail` из EXIF из первых 64 KiB через HTTP Range, до двух запросов одновременно и 24 видимых миниатюр. При list/выходе изображение удаляется и URL освобождается.

`#selection-bar[role=group][aria-label="Selected items"]`, `#selection-count[role=status]`, `.is-selected` отмечают выбранные элементы. Пакетные кнопки disabled без выбора. Горячие клавиши обходят редактируемые поля, меню и модальные окна. В `#file-menu[role=menu][aria-label="Item actions"]` кнопки имеют role=menuitem, а разделитель — role=separator и `[data-file-only]`. Фокус первой видимой команды, циклические ↑/↓, Escape/Tab закрывают с возвратом фокуса. Внешний клик закрывает, resize/scroll корректируют позицию или закрывают меню.

Go обрезает пробелы, нормализует имя в NFC и проверяет длину до 255 рун. Запрещены пустые имена, `.` и `..`, финальная точка, разделители, управляющие и bidi-символы. Переименование/перемещение учитывает коллизии без учёта регистра внутри родителя. Загрузка при коллизии может получить имя с суффиксом копии. Drag отклоняет тот же родитель, перенос папки в себя, повтор pending move и устаревшую цель. Сервер проверяет дерево и владельца, включая конкурентные изменения. Drop вне активного каталога не открывает локальный файл в браузере. Внешний drop по исчезнувшей карточке не перенаправляется в текущую папку. [index.html](../../../internal/web/templates/index.html), [app.js](../../../internal/web/static/js/app.js), [navigation.js](../../../internal/web/static/js/navigation.js), [directory.js](../../../internal/web/static/js/directory.js), [drag-drop.js](../../../internal/web/static/js/drag-drop.js), [thumbnails.js](../../../internal/web/static/js/thumbnails.js), [name.go](../../../internal/files/name.go).

### Поиск, публичные ссылки и корзина

| ID | Контрол и селектор | Действие и состояние |
| --- | --- | --- |
| `catalog.more.{scope}` | `#catalog-more`, Show more / Retry | Scope `search`, `shares`, `trash`. Продолжение по cursor или повтор, disabled при загрузке, скрывается без следующей страницы после успеха. |
| `search.open.{kind}.{id}` | `button.catalog-row-name[data-object-path]` | Открывает папку либо превью/детали файла. У дубликатов содержит уточнение file ID в accessible name, дата добавления и первые 8 знаков ID в строке, полный ID в title. |
| `search.parent.{kind}.{id}` | `button[aria-label^="Open containing folder for "]` | Open containing folder, открывает родителя или корень. |
| `shares.revoke.{id}` | `button[aria-label^="Revoke link for "]`, Revoke | Подтверждение и DELETE shares/{id}. |
| `trash.select.{kind}.{id}` | `.catalog-check input[type=checkbox]` | Select {name}, до 100 элементов. При очистке чекбокс скрыт. |
| `trash.select-loaded` | `#trash-select-all` | Select loaded / Clear selection, `aria-pressed`, учитывает лимит 100. |
| `trash.delete-selected` | `#trash-delete-selected` | Delete selected (n), видна при выборе. |
| `trash.empty` | `#trash-empty`, Empty trash | Подтверждение очистки всей корзины, включая незагруженные страницы. |
| `trash.restore.{kind}.{id}` | `button[aria-label^="Restore "]` | Restore действует до начала очистки и в пределах retention (по умолчанию 7 дней). |
| `trash.purge.{kind}.{id}` | `button[aria-label^="Delete permanently: "]` | Delete permanently даже после конца retention, пока очистка не началась. |

В трёх представлениях общий `#catalog-panel`, `#catalog-heading[tabindex="-1"]`, `#catalog-results > li.catalog-row`, `#catalog-feedback[role=status]`, `aria-busy` на списке. Курсорные страницы по умолчанию по 50. Есть загрузка, пустое состояние, ошибка/Retry, отмена устаревшего запроса и дедупликация. Поиск по имени среди активных файлов и папок, список содержит тип/размер/путь, `#search-count[role=status]` показывает число результатов либо n loaded · More results available. Public links показывает имя файла, даты создания и истечения активных ссылок. Trash показывает тип, исходный путь, удаление, Retained until / Retention ended. Cleaning up заменяет действия в строке. Удаление папки затрагивает вложения и отзывает ссылки. Restore возвращает исходное место или выбранное назначение, старые ссылки не восстанавливаются. Существуют отдельные подтверждения мягкого удаления и окончательной очистки. Последняя ставится в очередь, `#trash-cleanup` отслеживает статус примерно раз в 3 с, при ранее активной очистке делает до трёх повторов через 5 с при сбое. Исчезновение обработанных строк обновляет квоту, до этого удалённые файлы учитываются в использовании (`#trash-quota`). [catalog.js](../../../internal/web/static/js/catalog.js), [trash.go](../../../internal/files/trash.go), [shares/handlers.go](../../../internal/shares/handlers.go).

### Диалоги, превью и передачи

| ID | Контрол и селектор | Действие и состояние |
| --- | --- | --- |
| `item.rename.name` | `#rename-name` | Name, только rename, исходное имя выделено. |
| `item.share.duration` | `#share-duration`, Link expires after | 1 hour (3600), 1 day (86400), 7 days (604800, default), 30 days (2592000), 90 days (7776000). |
| `item.restore.destination` | `#restore-location`, Choose destination | При Restore вместо исходного места открывает выбор каталога. При `restore_destination_required` выбор открывается автоматически с ошибкой. |
| `item.destination.up` | `#move-up`, Parent folder | Вверх, скрыта в корне. |
| `item.destination.folder.{id}` | `#move-list .move-folder` | Войти в папку. Исключаются перемещаемая папка и выбранные папки для пакета. Путь показывает `#move-path[tabindex="-1"]`. |
| `item.destination.more` | `#move-more` | Show more folders / Retry folders, `#move-feedback` отображает загрузку/пусто/ошибку. |
| `item.cancel.{scope}` | `#item-cancel` | Cancel / Close / Stop after current item / Done. Scope `rename`, `move`, `delete`, `restore`, `share`, `revoke`, `batch-move`, `batch-delete`. |
| `item.submit.{scope}` | `#item-submit` | Rename / Move here / Delete / Restore / Restore here / Create link / Revoke. Scope как у Cancel. Disabled при запросе, завершённом пакетном результате либо переносе в исходную папку. |
| `trash.dialog.cancel` | `#trash-cancel`, Cancel | Отмена, исходный фокус. |
| `trash.dialog.confirm` | `#trash-confirm`, Delete permanently | POST trash/purge с выбранными kind/id или POST trash/empty. Disabled при запросе. |
| `share.result.link` | `#share-link`, Public link | Readonly textbox, при открытии фокус и выделение URL. |
| `share.result.copy` | `#share-copy`, Copy link | Clipboard API в secure context, запасной вариант через выделение и execCommand, при неудаче ручное копирование. |
| `share.result.close` | `#share-close`, Close share dialog | Закрытие и очистка поля с URL. |
| `share.result.done` | `#share-done`, Done | То же закрытие. |
| `preview.close` | `#preview-close`, Close preview | Первичный фокус. Закрывает, отменяет запрос, освобождает ресурсы превью и меняет запись истории. |
| `preview.download` | `#preview-download`, Download file | Нативное скачивание изображения или файла из File details. |
| `preview.pdf.download` | `#pdf-download`, Download PDF | Нативное скачивание PDF. |
| `preview.pdf.prev` | `#pdf-prev`, Previous page | Предыдущая страница, disabled на первой и до загрузки. |
| `preview.pdf.next` | `#pdf-next`, Next page | Следующая страница, disabled на последней и до загрузки. |
| `preview.pdf.zoom-out` | `#pdf-zoom-out`, Zoom out | Шаг ÷1.2, минимум 25%. |
| `preview.pdf.zoom-in` | `#pdf-zoom-in`, Zoom in | Шаг ×1.2, максимум 400%. |
| `preview.pdf.scroll` | `#pdf-scroll` | Прокрутка увеличенного canvas в PDF. |
| `transfer.toggle` | `#upload-toggle` | Collapse transfers / Expand transfers, `aria-expanded` и `aria-controls=upload-details`, свёрнутое содержимое hidden/inert. |
| `transfer.dismiss` | `#upload-dismiss`, Dismiss | Скрывает панель, сбрасывает результаты, возвращает фокус в текущий вид. Видна, когда все строки завершены, закрыты или окончательно отказано в создании сессии. |
| `transfer.pause.{id}` | `.transfer-row [data-action=pause]` | Pause, прерывает работу, фокус Resume, серверный прогресс сохраняется. |
| `transfer.resume.{id}` | `.transfer-row [data-action=resume]` | Resume в paused/failed. Запрашивает исходный файл, если байты ещё нужны и файла нет в памяти. |
| `transfer.cancel.{id}` | `.transfer-row [data-action=cancel]` | Cancel, прерывает текущий запрос, при необходимости находит сессию по request ID, затем DELETE, отражает серверный результат. |
| `transfer.picker.{id}` | `.transfer-row input[type=file][hidden]` | Нативный повторный выбор оригинала с проверкой имени, размера и ранее принятых частей. |

Диалоги используют `dialog.showModal()`, `hidden/inert/aria-hidden` после закрытия, `body.modal-open`, циклический Tab/Shift+Tab, Escape и клик на фон, возврат фокуса триггеру или видимому заголовку. Для жеста по фону и Escape используются `item.cancel.{scope}`, `trash.dialog.cancel`, `share.result.close`, `preview.close`, `admin.dialog.close`. `#item-dialog` labelledby `#item-title`, describedby `#item-name` с `#delete-description` для delete/revoke. `#item-form[aria-busy]`, `#item-error[role=alert]`. Move/rename посылают PATCH файлов/папок, Delete — DELETE, Restore — POST trash/{kind}/{id}/restore с опциональным destination_id. Пакеты выполняются последовательно, выводят completed/failed/unknown/not started и до пяти ошибок. Stop after current item прекращает отправку следующих, неизвестный исход прекращает серию, успешные объекты снимаются с выбора. `#trash-dialog` labelledby `#trash-dialog-title`, describedby `#trash-dialog-description`, первым фокусирует Cancel, ошибка в `#trash-error[role=alert]`. `#share-modal` labelledby `#share-modal-title`, `#share-expires` и `#share-feedback[role=status]`. Создание ссылки через POST files/{id}/shares. Общие краткие уведомления в `#status[role=status][aria-live=polite]`.

`#preview-modal` labelledby `#preview-title`, `#preview-file-name`, `#preview-spinner[role=status]` Loading preview…, `#preview-error[role=alert]`, `#preview-details` для прочих MIME (размер · MIME · дата). Для image MIME до 16 MiB, alt изображения — имя. PDF только application/pdf, до 32 MiB, локальный PDF.js, запросы ограниченными Range с проверкой 206/Content-Range. Лимит изображения и PDF canvas — 16 × 1024² пикселей, DPR canvas до 2, PDF начинает с fit-to-width (50–300%). `#preview-pdf-wrap` aria-label PDF preview, `#pdf-canvas` PDF page, `#pdf-page-info` и `#pdf-zoom-info` polite. Закрытие отменяет загрузку и рендер, уничтожает PDF-задачу и очищает временные URL. Нативное скачивание по ticket отдельно от жизненного цикла превью.

`#upload-panel` labelledby `#upload-heading` (Transfers), `#upload-summary[role=status][aria-live=polite]` — n of m uploaded, с to {destination} при общем известном назначении. Строки в `#upload-results[aria-label="File upload results"]`. `.transfer-bar[role=progressbar]` имеет `aria-label="Transfer progress for {name}"`, min/max 0/100 и `aria-valuenow`. `.upload-result[role=status]` сообщает состояние. Вкладка ведёт одну активную загрузку за раз. После очереди создаётся сессия, передаются части с подтверждением offset и выполняется серверная проверка. Успешная публикация отображается как Uploaded. Есть Waiting, Paused, Reconnecting…, Retrying…, Awaiting server confirmation, ready for verification, cancelling/cancelled, отказ, истечение, mismatch, недоступное назначение и неизвестный ответ. Запросы сессии используют GET/POST upload-sessions, GET/DELETE /{id}, GET /requests/{id}, PUT /{id}/parts/{offset}, POST /{id}/finalize. Продолжение сверяется с сервером после потери ответа или перезагрузки. В localStorage сохраняются UUID сессий по владельцу, файлы и токены туда не записываются. Размер должен быть безопасным JS integer. Лимиты и ошибки сервера включают размер, квоту, свободные байты, inodes, staging, конкурентные передачи, ёмкость журнала, целостность и отключение upload sessions. [index.html](../../../internal/web/templates/index.html), [app.js](../../../internal/web/static/js/app.js), [transfers.js](../../../internal/web/static/js/transfers.js), [session_http.go](../../../internal/upload/session_http.go).

## Административная панель

Данные — `/api/v1/admin/*`. Навигация `#admin-nav[aria-label=Administration]` и активная ссылка `aria-current=page`, заголовок `#admin-title[tabindex="-1"]`, действия `#admin-actions`, данные `#admin-content`. Текстовые поля и селекты имеют вложенный label. В пейджерах по 20 строк, без суммарного числа страниц, query trim, текстовый debounce 280 мс, остальные поля обновляют сразу. Фильтр сбрасывает cursor и результаты, прерывает прошлый запрос. `.admin-results[aria-busy]`, Loading…/ошибка в `role=status`. Previous/Next недоступны на границе и при загрузке, весь пейджер скрыт на единственной странице. `#admin-status[role=status]` показывает исход операций. Обновление ручное.

| ID | Контрол и селектор | Действие и состояние |
| --- | --- | --- |
| `admin.brand` | `.admin-brand a.brand`, GoCloudEngine files | Переход на `/files`. |
| `admin.back` | `.admin-sidebar-footer a.sidebar-link`, Back to files | Переход на `/files`, footer скрыт при ≤800 px. |
| `admin.nav.overview` | `#admin-nav a[href="/admin"]`, Overview | Instance, Accounts, Application resources, PostgreSQL pool. |
| `admin.nav.users` | `#admin-nav a[href="/admin/users"]`, Users | Таблица аккаунтов и их изменение. |
| `admin.nav.storage` | `#admin-nav a[href="/admin/storage"]`, Storage | Filesystem, Account usage, Upload reconciler. |
| `admin.nav.security` | `#admin-nav a[href="/admin/security"]`, Security | Two-factor authentication, Session health, управление конкретным аккаунтом. |
| `admin.nav.audit` | `#admin-nav a[href="/admin/audit"]`, Audit log | События административных действий. |
| `admin.refresh.{scope}` | `#admin-actions` → Refresh | Scope `overview`, `users`, `storage`, `security`, `audit`. Сводка перечитывается, пейджер начинает с первой страницы с текущими фильтрами, Security обновляет также выбранный аккаунт и открытый picker. |
| `admin.filter.email.{scope}` | `.admin-filters input[name=q]`, Search by email | Scope `users`, `storage`, `account-picker`. Search, максимум 254, placeholder Email address. |
| `admin.filter.role.{scope}` | `.admin-filters select[name=role]`, Role | Для тех же трёх scope. All roles / Administrators (`admin`) / Users (`user`). |
| `admin.filter.status.{scope}` | `.admin-filters select[name=blocked]`, Status | Для тех же scope. All statuses / Active (`false`) / Blocked (`true`). |
| `admin.page.prev.{scope}` | `.admin-page-control` → Previous | Scope `users`, `storage`, `audit`, `account-picker`, `sessions`. Возврат по стеку курсоров. |
| `admin.page.next.{scope}` | `.admin-page-control` → Next | Те же scope, `next_cursor`, видимый индекс Page n. |
| `admin.users.create` | `#admin-actions` → Create account | Открывает форму нового аккаунта. |
| `admin.users.edit.{id}` | Accounts row → Edit | Открывает заполненную форму. |
| `admin.users.security.{id}` | Accounts row → `a[href^="/admin/security?account_id="]`, Security | Открывает управление безопасностью выбранного аккаунта. |
| `admin.security.find` | Find account | Toggle `#security-picker`, `aria-controls`, `aria-expanded`. Первое открытие создаёт фильтры, фокусирует Search by email. |
| `admin.security.own` | My account | Выбирает текущего администратора. |
| `admin.security.setup` | Set up my 2FA | Ссылка `/settings/2fa?return=/admin/security` (URL encoded). |
| `admin.security.manage.{id}` | Matching accounts row → Manage | Выбирает аккаунт, обновляет URL, фокусирует h3 email. Показывает TOTP enabled/disabled и активные сессии. |
| `admin.security.reset.{id}` | Reset password | Редактор временного пароля. |
| `admin.security.revoke-all.{id}` | Revoke all sessions | Открывает шаг подтверждения с последующим завершением всех сессий аккаунта. |
| `admin.security.revoke.{family-id}` | Active sessions row → Revoke | Открывает шаг подтверждения с последующим завершением семейства токенов. |
| `admin.audit.operation-id` | `input[name=operation_id]`, Operation ID | Search, UUID, максимум 36. |
| `admin.audit.account-id` | `input[name=account_id]`, Account ID | Search, UUID, максимум 36. |
| `admin.audit.action` | `select[name=action]`, Action | All actions или `create_user`, `update_user`, `reset_password`, `revoke_sessions`, `revoke_session`, `bootstrap_admin`, `promote_admin`, `recover_admin_totp`. |
| `admin.audit.from` | `input[type=datetime-local][name=from]`, From (local time) | Нижняя граница, локальный ввод преобразуется в ISO UTC. |
| `admin.audit.to` | `input[type=datetime-local][name=to]`, To (local time, exclusive) | Исключающая верхняя граница. При двух границах требуется From < To. |
| `admin.table.scroll.{scope}` | `.admin-table-scroll[role=region][tabindex="0"]` | Фокусируемая область горизонтальной прокрутки. Scope `accounts`, `usage`, `matching-accounts`, `sessions`, `events`. Именуется заголовком таблицы. |
| `admin.dialog.close` | `#admin-dialog-close`, Close dialog | Доступна вне pending операции, возвращает фокус. |
| `admin.editor.email.{scope}` | `#admin-dialog input[name=email]`, Email | Scope `create`/`edit`, required, max 254. |
| `admin.editor.role.{scope}` | `#admin-dialog select[name=role]`, Role | Scope `create`/`edit`, User (`user`) / Administrator (`admin`). |
| `admin.editor.status` | `#admin-dialog select[name=blocked]`, Status | Только edit, Active (`false`) / Blocked (`true`). |
| `admin.editor.password.{scope}` | `#admin-dialog input[name=temporary_password]`, Temporary password | Scope `create`/`reset`, required, autocomplete new-password. |
| `admin.editor.quota.{scope}` | `#admin-dialog select[name=quota_mode]`, Storage quota | Scope `create`/`edit`, Instance default / Keep current для default, Set a limit in bytes (`limited`), Unlimited (`unlimited`). |
| `admin.editor.bytes.{scope}` | `#admin-dialog input[name=quota_bytes]`, Quota in bytes | Scope `create`/`edit`. Hidden/disabled до limited, затем required, numeric, 0 или целое без ведущих нулей, ≤19 цифр и ≤9223372036854775807. |
| `admin.editor.cancel.{scope}` | `#admin-dialog .modal-actions` → Cancel | Scope `create`/`edit`/`reset`. Закрывает редактор. |
| `admin.editor.continue.{scope}` | `#admin-dialog .modal-actions` → Continue | Те же scope. Валидирует ввод и переводит на reauth. Edit требует хотя бы одно изменение. |
| `admin.confirm.password` | `#admin-dialog input[name=password]`, Current password | Required, current-password, исходный фокус. |
| `admin.confirm.code` | `#admin-dialog input[name=totp_code]`, Six-digit authenticator code | Required, numeric, one-time-code, 6 цифр. |
| `admin.confirm.setup` | `#admin-dialog a.admin-setup-link`, Set up two-factor authentication | Переход на свою 2FA, с return на текущий раздел. |
| `admin.confirm.back` | `#admin-dialog .modal-actions` → Back | Create/Edit/Reset: возвращает редактор со введёнными значениями, очищает reauth. |
| `admin.confirm.cancel` | `#admin-dialog .modal-actions` → Cancel | Revoke/Revoke all: закрывает шаг подтверждения. |
| `admin.confirm.submit.{action}` | `#admin-dialog .modal-actions [type=submit]`, Confirm {action label} | `create_user`, `update_user`, `reset_password`, `revoke_sessions`, `revoke_session`. |
| `admin.outcome.audit.{scope}` | Check Audit log | Scope `dialog` в `#admin-dialog-body`, `status` в `#admin-status`. Ссылка с operation_id либо account_id. |

Доступные таблицы:

| Таблица | Столбцы | Пустое состояние |
| --- | --- | --- |
| Accounts | Email, Role, Status (+ Password change required), Quota, Actions | No matching accounts. |
| Account usage | Email, Quota, Used, Reserved | No matching accounts. |
| Matching accounts | Email, Role, Actions | No matching accounts. |
| Active sessions | Session (family ID), Last issued, Refresh expires, Session expires, Actions | No active sessions. |
| Events | Action (+ Web/CLI/Setup), Time, Account IDs (Actor/Target/Session), Changes, Operation ID | No matching events. |

Таблицы `table.admin-table`, `thead th[scope=col]`, `tbody tr`, пустое состояние `.admin-empty`. Пользовательские значения вставляются как текст. Audit Changes показывает Email/Role/Status/Quota со старым и новым значением через `→`, если старое доступно. Некорректный UUID или интервал показывают ошибку без чтения. CLI/Setup-события видны в Audit, операции выполняются вне браузера.

Редактор `#admin-dialog` labelledby `#admin-dialog-title`, describedby `#admin-dialog-description`. Поля и шаги создаются в `#admin-dialog-body`, ошибки `role=alert`. Reauth требует административную сессию с TOTP, текущий пароль и свежий код. POST reauth выдаёт одноразовое подтверждение со сроком 120 с для конкретной операции, далее `X-Admin-Confirmation` прикладывается к одному запросу POST users, PATCH users/{id}, POST users/{id}/reset-password, DELETE users/{id}/sessions или DELETE users/{id}/sessions/{family_id}. При отправке поля readOnly, Back/Cancel/Confirm/Close disabled, Escape и фон не закрывают шаг. Обрабатываются ошибки отсутствующей 2FA с фокусом на setup, неверный или уже использованный код, просроченное подтверждение, квота ниже использованных/зарезервированных байтов, защита последнего активного администратора, дубликат email, потеря роли/сессии. Код очищается после попытки. Создание/сброс требуют нового пароля при следующем входе. Сброс завершает сессии и сохраняет TOTP. Успех закрывает диалог, обновляет экран и проверяет свой доступ при действии на себя. При 5xx или потере ответа во время записи появляется Check operation outcome и ссылка в Audit. Повтор записи автоматически не выполняется. [admin.html](../../../internal/web/templates/admin.html), [admin.js](../../../internal/web/static/js/admin.js), [accounts_http.go](../../../internal/administration/accounts_http.go), [confirmations.go](../../../internal/administration/confirmations.go).

## Форматирование метрик

| Область | Поля и формат |
| --- | --- |
| Overview · Instance | Version — исходная строка. Uptime — `Xd Yh`, `Xh Ym`, `Xm` по целым компонентам или секунды ниже минуты. PostgreSQL — Ready / Unavailable / Unknown. |
| Overview · Accounts | Total accounts, Administrators, Active administrators, Blocked accounts — счётчики `en-US`, группировка тысяч, десятичные строки парсятся через BigInt. |
| Overview · Application resources | Memory current/limit из cgroup и Go heap objects/Go mapped memory из runtime — точное число с группировкой + ` B`. CPU usage — накопленные микросекунды + ` µs`, CPU quota — исходное число + ` cores`. Goroutines и Go scheduler threads — счётчики. |
| Overview · PostgreSQL pool | Open connections, In use, Idle, Maximum open, Waits — счётчики. Wait time — `en-US`, до двух дробных знаков + ` s`. |
| Storage · Filesystem | Total capacity всегда Unknown в текущем UI. Free space — байты, Available inodes — счётчик. |
| Storage · Account usage | Quota, Used, Reserved — точные десятичные строки → BigInt → `en-US` + ` B`. Для quota значение null отображается Unlimited, ноль — `0 B`. Формат распространяется на Users и Audit. Например, `9223372036854775807` → `9,223,372,036,854,775,807 B`. |
| Storage · Upload reconciler | Last sample — локальная дата/время. Journal size, Quota reservations, Disk reservations — байты. Journal rows, Pending, Committed, Aborted, Pending due, Cleanup due, Overdue — счётчики. Pending lag и Cleanup lag — секунды, до двух знаков. |
| Security | Enabled accounts, Disabled accounts, Active admins without TOTP, Active sessions, Sessions with MFA, Pending password changes — счётчики. |
| Общее в админке | Пропуски/неподдерживаемые байты — Unknown. Байты принимаются только как строки цифр. Даты используют locale браузера, `dateStyle:medium`, `timeStyle:short`, invalid → Unknown. Табличные цифры в `.admin-table` и `.admin-metric dd`. ID моноширинные. |
| Пользовательская квота | `#storage-detail` показывает `{used} used of {quota}` или `{used} used`. `#storage-text` показывает округлённый процент или `<1%` при 0<p<1. Ширина `#storage-fill` с одним дробным знаком, ограничивается 0–100%, warn от 80%, danger от 95%. `.storage-bar[role=progressbar][aria-label="Storage usage"][aria-describedby=storage-detail]` получает округлённый aria-valuenow. При unlimited или нулевой квоте процент и бар скрыты, `#storage-quota` — Unlimited quota / 0 B quota. Начальное Calculating usage…, при сбое Storage usage is unavailable. |
| Передача | Бинарные `B/KiB/MiB/GiB/TiB`, английская группировка и до двух дробных знаков. `.transfer-measure` показывает confirmed of total, дополнительно sent, размер/с и округлённое вверх `~N s left` или `~N min left`. Title — точные подтверждённые и общие байты с группировкой. aria-valuenow — целое вниз по sent, 100% может предшествовать commit. Нулевой файл даёт 100% при завершении. |
| Каталог и публичный файл | Карточки/детали — деление на 1024 с подписями `KB/MB/GB/TB`, один дробный знак до 100, далее целое, малые размеры в B. Поиск и sidebar используют тот же формат, что Transfers. Публичный файл из Go — целые B или один дробный знак `KiB/MiB/GiB/TiB`. Дата карточки — английская day/month short/year. Поиск/Trash/Public links используют `toLocaleString()`, expiry в Share modal — `toLocaleString("en")`. |

UI читает административные JSON snapshots. `/metrics` при включении отдаёт текстовые `gce_*` счётчики и гистограммы, отдельно от отображаемых карточек. RuntimeSnapshot также содержит released memory, runtime memory limit, GC cycles и GC CPU seconds без карточек UI. [statistics.go](../../../internal/administration/statistics.go), [runtime.go](../../../internal/diagnostics/runtime.go), [cgroup.go](../../../internal/diagnostics/cgroup.go), [metrics.go](../../../internal/diagnostics/metrics.go), [admin.js](../../../internal/web/static/js/admin.js), [transfers.js](../../../internal/web/static/js/transfers.js).

## Движение и адаптивность

| Область | Текущее поведение |
| --- | --- |
| Общие контролы | Цвет, фон, граница и transform кнопок за 120 мс со стилями hover/active/focus-visible/disabled. Sidebar-link меняет фон и цвет за 120 мс. Карточка меняет border/background/opacity за 120 мс, включая drag feedback. |
| Mobile drawer | Slide по transform и fade подложки за 220 мс, с отложенным visibility на выходе. При ≥1024 px постоянная боковая панель без transition. |
| Файлы, поиск, Trash, Public links | `reveal-content` 190 мс для появления контейнеров и `.listing-arrival` первой порции. Skeleton/pseudo-element пустого busy списка — 650 мс ×2 alternate. Дополнительные страницы добавляются сразу. Grid/list переключает геометрию сразу и запускает Web Animations fade opacity .6→1 на 190 мс. |
| Меню и диалоги | Меню opacity/translateY и дискретный display за 140 мс. Нативные диалоги и backdrop — opacity/discrete display/overlay 180 мс. `.modal-card` и `.preview-card` — `reveal-dialog` с подъёмом 6 px. `@starting-style` задаёт начало входа. |
| Transfers и status | Панель и toast opacity/translateY 180 мс, содержимое Transfers fade 180 мс, chevron поворачивается за 120 мс. Уведомление скрывается через 3.5 с, ошибка через 6 с. |
| Без отдельной анимации | Смена темы, шаги Login/2FA/Admin внутри существующей поверхности, табличные строки/числа и смена страниц админки, изменения ширины полосы квоты и заполнения полосы передачи, появление изображений в превью и миниатюр, PDF-страницы и зум canvas, loader-icon в Preview. Подсветка drop-zone и крошки переключается сразу. Карточки используют общий transition. |
| Reduced motion | `prefers-reduced-motion: reduce` ставит пять motion-переменных в 0 ms, отключает skeleton pulse. JS читает `--motion-route` и пропускает fade при 0. |

Общий CSS — локальный Inter, системные fallback, цветовые/типографические/размерные токены в `app.css` и `html.dark`, локальный Tailwind и SVG Lucide. В файлах — адаптивная сетка/список, на coarse pointer цели основных контролов 44 px, поля 16 px. В админке sticky sidebar на широких экранах, при ≤800 px пять пунктов навигации сверху, таблицы прокручиваются внутри региона, при ≤480 px сетка метрик в две колонки. [app.css](../../../internal/web/static/css/app.css), [admin.css](../../../internal/web/static/css/admin.css), [directory.js](../../../internal/web/static/js/directory.js).

## Контракты browser acceptance

Наблюдения из исходников, без запуска. Browser jobs CI покрывают Chromium и Firefox для основных пользовательских сценариев и RC3.7. Проверки завязаны на текущие accessible names, селекторы из инвентаря, текст состояний, focus, URL и запросы. Необязательные снимки используют выключенные анимации.

| Suite | Что проверяет |
| --- | --- |
| [rc37_browser.py](../../../test/acceptance/rc37_browser.py) | Все прямые admin URL и return после входа, навигация Administration с `aria-current=page`, Ready/Unknown, Refresh, фильтры/пейджеры Page 1/2, безопасный текст в `#admin-content tbody tr`, отсутствие вставленных `img`, точные int64-байты. Light/dark, 1440×900 и 390×844, нет горизонтального переполнения документа/исключений. `#admin-dialog` проверяется через labels и имена кнопок: Create/Edit, Continue → пароль в фокусе, reuse TOTP очищает поле, Back сохраняет значения, истёкшее подтверждение, последний админ, quota conflict, исход неизвестен с Audit link по operation ID и исчезновением Confirm. Проверяются временный пароль, reset сохраняет TOTP, выборочный/полный отзыв, возврат к 2FA, Access denied и скрытая навигация после потери роли. |
| [beta7_browser.py](../../../test/acceptance/beta7_browser.py) | Login/TOTP и autocomplete, `html.dark` после reload, узкий экран, ошибки размера и сервера, lost receipt, pause/F5/reselect неверного и верного файла, offline/reconnect, cancel. `.transfer-row/.upload-result/.transfer-measure`, `#upload-summary`, `#upload-details.inert`, 100% и 0 of 1 до серверного commit, точный title байтов. Distinct ID при одинаковых путях поиска. Trash: Cancel и возврат фокуса, Cleaning up после purge, рестарт, выбор/empty и освобождение квоты. List view `aria-pressed` и persistence, title длинного имени, `.file-date`, 44 px при 320×640 и reduced motion. Batch partial success, modifier range, Ctrl+A, F2, Delete, Escape и `/`. EXIF `.file-thumbnail`, единственный `bytes=0-65535`, удаление изображения и отзыв URL в list. |
| [beta5_browser.py](../../../test/acceptance/beta5_browser.py) | Searchbox debounce, устаревший запрос aborted, 50 loaded · More results available → 152 results, `#catalog-results > li`, Retry, фокус первой новой строки, возврат фокуса после Escape из File details. На мобильном: создание ссылки со сроком через Link expires after, textbox Public link, удаление дерева и 404 ссылки, restore с недоступным исходным путём и фокусом `#move-path`, revocation cancel и confirm. Операторский reset завершает старые сессии и сохраняет TOTP. |
| [beta5_navigation.py](../../../test/acceptance/beta5_navigation.py) | Deep link и bookmark папок, Back/Forward, auth return и same-origin ограничения, крошки и фокус. История поисковой выдачи и preview overlay, direct file preview, закрытие без потери контекста. Недоступные/чужие UUID, поздние ответы, Retry/Home. Публичная landing с Download file и корректными байтами, HEAD и Range. Также 404 HTML/JSON, no-store/no-referrer, токен отсутствует в HTML, системная/сохранённая тема. |
| [beta5_directory.py](../../../test/acceptance/beta5_directory.py) | Native drag/drop папок и файлов по карточкам/крошкам, серверные конфликты, повторы/отмена, внешний drop на карточку, свободное место и крошку, исчезнувшая цель. `#drop-zone`, `#drop-hint`, `.drop-target`, `#directory-empty`, счётчики и скрытие секций. Мобильное меню с inert и `aria-expanded`, ровно один видимый набор New folder/Upload files, зафиксированное назначение picker при смене маршрута, квота/restore/janitor, touch для поиска, Trash, Public links и Move на трёх viewport. |
| [beta4_browser.py](../../../test/acceptance/beta4_browser.py), [b5_browser.py](../../../test/acceptance/b5_browser.py) | Независимые счётчики и продолжения, 5001 папка доступна по мере подгрузки, поздние страницы не меняют новый каталог, повтор продолжается с нужного cursor. Rename/Move, конфликты, Delete/Cancel, загрузка при навигации, возврат фокуса, drawer, клавиатура и нативный download. Контракты `#folder-more`, `#file-more`, `#file-retry`, `#move-list`, `#move-more`, `#item-error`, `.file-card-actions`. |
| [b7_e2e.py](../../../test/acceptance/b7_e2e.py) | На реальном backend проверяется пагинация 1001 папки, `#upload-summary`, Preview {name}, `#preview-image` и download с ошибкой в `#status`. Для PDF проверяются `Page 1 of 2`/Page 2, canvas/zoom, reopen/reset, скачивание. Большой download без JS Blob и закрытие Go reader при отмене. TOTP setup/confirm и replay, refresh/logout между вкладками. |
| [b4_browser.py](../../../test/acceptance/b4_browser.py) | Браузерная сессия через `session.read()`, единственная ротация для двух вкладок, reload из IndexedDB, logout/storage event, прерванные refresh, смена аккаунта, поздний login, Web Locks и insecure dev origin. Нет воскрешения прежней сессии. |
| [beta7_large_upload.py](../../../test/acceptance/beta7_large_upload.py), [beta7_performance.py](../../../test/acceptance/beta7_performance.py) | Большой файл и отклонение через `#file-input`, `.upload-result`, `#upload-dismiss`. Производительность входа, каталога, курсорной пагинации и поиска по `#folder-count`, `#file-count`, `#global-search`, `#catalog-results`. |
| [pdf_test.mjs](../../../test/acceptance/pdf_test.mjs), [b8_test.cjs](../../../test/acceptance/b8_test.cjs), [session_test.cjs](../../../test/acceptance/session_test.cjs), [browser_fixture.js](../../../test/acceptance/browser_fixture.js) | Сопутствующие проверки JS охватывают PDF-задачи, bounded Range и очистка canvas, нативный download-ticket без Blob и поздних скачиваний после logout, 401/replay и неизвестный исход upload, миграцию и блокировку refresh. `__gceBrowserFixture.start/wait/snapshot` различает действительно settled promise, таймаут и смену документа, хранит только диагностику без значений запросов. |

## Референс и рамки RC4

В рабочем дереве JPEG находится по пути [references/dashboard-reference.jpg](references/dashboard-reference.jpg) (1920×1500). Верхняя область выделяет название и компактные метаданные. Сводка разделена на три колонки с крупными значениями. Ниже в общей колонке фильтр и плотные строки, рядом узкая колонка контекста. Характерны тонкие границы, тёмные поверхности и редкие цветовые акценты. Для будущего RC4 задан сдержанный glassmorphism, плотность и композиция по референсу, светлая и тёмная темы, компактность, выразительная типографика и плавные микровзаимодействия без типового AI-dashboard. Рамки RC4 включают Go, PostgreSQL, Vanilla JS, текущий стек CSS, два долгоживущих контейнера и 1 GiB RAM.

`AGENTS.md` и `AGENTS.override.md` в рабочем дереве не найдены. В родительских каталогах проверен `AGENTS.md`. Историческая заметка зафиксирована в [RC1_ACCEPTANCE.md](../../RC1_ACCEPTANCE.md). Инвентаризация статическая, runtime и визуальное поведение в браузере в этом проходе не проверялись.
