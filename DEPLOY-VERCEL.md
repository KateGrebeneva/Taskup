# Taskup на Vercel + Supabase

| Часть | Где работает |
|---|---|
| web, auth, core, mcp | Vercel Services (контейнеры) |
| Telegram-бот | Vercel Daemons |
| PostgreSQL | Supabase |
| Redis (сессии, пользователи, очередь бота) | Upstash |

Маршруты и связи сервисов описаны в `vercel.json` (вместо nginx и docker-compose).
Контейнеры, Services и Daemons у Vercel пока в статусе Beta.

## 1. Supabase

1. Создайте проект на supabase.com, регион **Frankfurt (eu-central-1)**. Сохраните пароль базы.
2. Нажмите **Connect** и возьмите строку **Session pooler** (порт 5432, не 6543).
3. Добавьте в конец `?sslmode=require&pool_max=5`. Спецсимволы в пароле кодируются (`@` = `%40`).

Таблицы создаст сервис `core` при первом обращении. Вручную SQL выполнять не нужно.

`sslmode=require` шифрует соединение, но не проверяет сертификат сервера. Для проверки
скачайте корневой сертификат в настройках базы, положите его текст в переменную `PG_CA_CERT`
и замените `require` на `verify-full`.

## 2. Upstash

Создайте базу Redis в том же регионе и возьмите строку подключения по TCP с TLS:
`rediss://default:ПАРОЛЬ@xxxx.upstash.io:6379` (не REST URL).

## 3. Vercel

1. Залейте проект в GitHub. Файл `.env` в репозиторий не добавляйте.
2. На vercel.com: **Add New → Project**, выберите репозиторий. Если спросит Framework Preset, выберите **Services**.
3. До первого деплоя добавьте переменные в **Settings → Environment Variables**:

| Переменная | Значение |
|---|---|
| `APP_URL` | `https://имя-проекта.vercel.app` (без `/` в конце) |
| `DATABASE_URL` | строка из Supabase |
| `REDIS_ADDR` | строка из Upstash |
| `WEB_SECRET`, `TG_SECRET`, `MCP_SECRET` | три разные случайные строки (`openssl rand -hex 32`) |
| `DEV_LOGIN` | `0`. Обязательно: иначе на сайт можно войти под любым именем |
| `ADMIN_EMAILS` | ваш email |
| `YANDEX_ID`, `YANDEX_SECRET`, `GITHUB_ID`, `GITHUB_SECRET` | ключи OAuth |
| `TG_TOKEN`, `TG_BOT_USERNAME` | из BotFather |
| `YANDEX_AI_API_KEY`, `YANDEX_FOLDER_ID`, `YANDEX_MODEL` | для ИИ-помощника |

`AUTH_URL` и `CORE_URL` не задавайте: их подставляет Vercel.

4. **Deploy**. Бот запускается только в production.

## 4. Адреса возврата для входа

- Яндекс: `https://имя-проекта.vercel.app/oauth2/callback/yandex`
- GitHub: `https://имя-проекта.vercel.app/oauth2/callback/github`
  (у GitHub один callback на приложение, поэтому для сайта заведите отдельное).

## 5. Проверка

Откройте сайт, войдите, создайте проект и задачу, напишите боту `/start`.
Ошибки смотрите в **Logs** проекта. Локального бота с тем же `TG_TOKEN` остановите.

## Ограничения бесплатных тарифов

- **Бот.** На Hobby у Daemons 420 ГБ-часов памяти в месяц. При 1 ГиБ это около 17 дней
  непрерывной работы, потом бот встанет до 1-го числа. Когда не нужен, остановите его в разделе Daemons.
- **Upstash.** 500 тысяч команд в месяц. Бот настроен экономно (`BRPOP_SEC=30`, `NOTIFY_SEC=120`),
  поэтому уведомления и подтверждение входа могут приходить с задержкой. Следите за расходом.
- **Холодный старт.** После 5 минут без запросов первый ответ будет медленнее.
