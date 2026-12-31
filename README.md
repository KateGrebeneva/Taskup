# Taskup - канбан для команды

## Запуск

```sh
cp .env.example .env      # впишите секреты (openssl rand -hex 32)
docker compose up --build
```

Открыть http://localhost:8080.

Без ключей Яндекса/GitHub для локальной проверки: `DEV_LOGIN=1` в `.env`,
на странице входа - «Другие способы» → «Тестовый вход». На настоящем сервере не включать.

Несколько копий сервисов: `docker compose up --scale web=2 --scale core=2 --scale auth=2 --scale bot=2`
(`puller` должен быть один).

## Модули

| Модуль | Язык | Где |
|---|---|---|
| Сервер авторизации | Go | `cmd/auth` |
| Ресурсный сервер ядра | Go | `cmd/core` |
| Web-бэкенд и фронтенд | Go, JS | `cmd/web` |
| MCP-сервер | Go | `cmd/mcp` |
| Telegram: пуллер и бот | C++17 | `telegram` |
| Обратный прокси | nginx | `deploy` |

Общий код Go: `internal/pg` (клиент PostgreSQL), `internal/redis` (клиент Redis), `internal/kit` (JWT, JWKS, ответы).
Сторонних библиотек нет; в C++ используется только OpenSSL.

## База данных

Ядро хранит проекты в PostgreSQL. Миграции лежат в `migrations/` и применяются сами
при старте ядра (список применённых - в таблице `schema_migrations`).

Откат последней миграции вручную (данные её таблиц удаляются):

```sh
docker compose stop core
docker compose exec -T postgres psql -U taskup -d taskup -v ON_ERROR_STOP=1 < migrations/003_comments_files.down.sql
docker compose exec postgres psql -U taskup -d taskup -c "DELETE FROM schema_migrations WHERE version='003_comments_files'"
```

Новую миграцию добавляйте файлом `004_имя.up.sql` (и `.down.sql`); применённые не меняйте.
Клиент PostgreSQL свой (`internal/pg`), без TLS: база должна быть во внутренней сети.

## Настройка

- Яндекс ID: redirect URI `http://localhost:8080/oauth2/callback/yandex`
- GitHub: callback `http://localhost:8080/oauth2/callback/github`
- Telegram: `TG_TOKEN` от @BotFather, затем боту `/help`
- Кнопка бота на сайте: `TG_BOT_USERNAME` - имя бота без `@`
- OAuth-клиенты: `/admin/clients` (админы из `ADMIN_EMAILS`); поддержан CIMD
- MCP: адрес `http://localhost:8080/mcp`, client_id `mcp-client`,
  redirect `http://127.0.0.1:33418/callback`

## Роли

- `owner` - всё, включая участников и удаление проекта
- `editor` - колонки и задачи
- `viewer` - только чтение

Участника добавляют по ID из его «Профиля».

## Чего нет по сравнению с ТЗ и схемой

- **MongoDB**: пользователи и сессии сервера авторизации лежат в Redis (с AOF).
- **Администрирование**: пользователи и OAuth-клиенты доступны через API, без интерфейса.
- **Бот**: проекты, доска, новая задача, перемещение, срок. Участников, комментариев и вложений нет.
- **MCP**: список и просмотр проектов, создание проекта, создание и изменение задач.
- Коды ошибок, тексты страниц и имена ключей сверены с ТЗ только частично.
  Перед сдачей пройдите `details/` по пунктам.

## Проверка

`tests/run.sh` поднимает всё локально (без Docker и nginx) и проходит вход, права,
вход по коду, MCP и бота (вместо Telegram - заглушка).

Не проверено: настоящие Яндекс, GitHub и Telegram, сборка Docker-образов.

## Новые интерфейсы и интеграции

- Swagger UI: `https://ВАШ-ДОМЕН/docs`; спецификация: `/openapi.yaml`.
- React Mini App: `/miniapp`. Страница использует React 18 и существующий API через сессионную cookie. Если пользователь ещё не вошёл, откроется `/login`; после входа Mini App можно открыть повторно. В карточках доступны просмотр задач и смена колонки/статуса; отдельно показываются участники проекта и исполнители.
- Telegram: бот прикладывает кнопку «Открыть Taskup» к сообщениям. На HTTPS URL она отправляется как Telegram Web App button. После `/login` бот проверяет изменения задач примерно раз в минуту и присылает уведомления о новых и изменённых карточках. Первый проход создаёт базовый снимок и не рассылает старые задачи.
- ИИ-помощник: открывается кнопкой «Помощник» или значком в левом меню. Сообщения отправляются на серверный `/assistant/chat`; ключ Yandex Cloud не передаётся в браузер.

### YandexGPT

`YANDEX_ID` и `YANDEX_SECRET` в `.env` предназначены для OAuth-входа через Яндекс ID. Для генеративного помощника нужен отдельный API-ключ Yandex Cloud AI Studio и ID каталога:

```dotenv
YANDEX_AI_API_KEY=ваш_api_key
YANDEX_FOLDER_ID=ваш_folder_id
YANDEX_MODEL=yandexgpt/latest
```

Ключу сервисного аккаунта требуется scope `yc.ai.foundationModels.execute` и роль `ai.languageModels.user` в каталоге. См. официальную документацию: https://aistudio.yandex.ru/en/docs/ai-studio/operations/get-api-key и https://aistudio.yandex.ru/en/docs/ai-studio/operations/generation/completions-basic.

После изменения `.env` пересоберите сервисы:

```sh
docker compose up -d --build web bot puller nginx
```

### Первый запуск и проверка

1. Скопируйте `.env.example` в `.env`, заполните секреты PostgreSQL, WEB/TG/MCP и параметры OAuth. Не публикуйте `.env` и не добавляйте его в git.
2. Для YandexGPT добавьте `YANDEX_AI_API_KEY` и `YANDEX_FOLDER_ID`. Если их пока нет, сайт и остальные функции работают, но endpoint помощника вернёт `assistant_not_configured`.
3. Укажите `APP_URL` как публичный HTTPS-адрес сайта. Telegram Web App требует HTTPS; локальный `http://localhost:8080` подходит для проверки сайта, но не полноценного запуска Mini App из Telegram.
4. Установите этот HTTPS URL в настройках Web App у бота через BotFather (домен должен совпадать с `APP_URL`).
5. Запустите `docker compose up --build`, откройте сайт и войдите. В Telegram отправьте `/login` и завершите вход по ссылке/коду. Уведомления начнутся после начального снимка задач.
6. Проверьте `/docs`, `/miniapp`, чат ИИ на сайте и кнопку «Открыть Taskup» в ответе бота


## Интерфейс

Палитра и кнопки общие: `cmd/web/static/theme.css`. Гостям на `/` показывается лендинг, вход - `/login`.
Чекбокс переносит задачу в последнюю колонку, повторный клик - в предпоследнюю.
Отдельной регистрации по паролю нет: аккаунт создаётся при первом входе через Яндекс ID или GitHub.
