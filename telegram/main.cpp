// Telegram-клиент. Режимы: `bot puller` - забирает обновления в очередь,
// `bot worker` - обрабатывает очередь (копий может быть несколько).
#include <map>
#include <chrono>
#include <cstdlib>
#include <ctime>
#include <iostream>
#include <thread>

#include "json.hpp"
#include "net.hpp"

using std::string;

static string env(const char* k, const string& def) {
    const char* v = std::getenv(k);
    return v && *v ? v : def;
}

static const string TG = env("TG_API", "https://api.telegram.org") + "/bot" + env("TG_TOKEN", "");
static string trimSlash(string s) {
    while (!s.empty() && s.back() == '/') s.pop_back();
    return s;
}
static const string AUTH = trimSlash(env("AUTH_URL", "http://localhost:8081"));
static const string CORE = trimSlash(env("CORE_URL", "http://localhost:8082"));
static const string SECRET = env("TG_SECRET", "");
static const string APP = env("APP_URL", "https://example.invalid");

static void pause_ms(int ms) { std::this_thread::sleep_for(std::chrono::milliseconds(ms)); }

static string urlencode(const string& s) {
    static const char* hex = "0123456789ABCDEF";
    string r;
    for (unsigned char c : s) {
        if (isalnum(c) || c == '-' || c == '_' || c == '.' || c == '~') r += c;
        else { r += '%'; r += hex[c >> 4]; r += hex[c & 15]; }
    }
    return r;
}

static Response oauth(const string& path, const string& form) {
    return http("POST", AUTH + path, "client_id=telegram&client_secret=" + urlencode(SECRET) + "&" + form,
                "application/x-www-form-urlencoded");
}

static void say(const string& chat, const string& text) {
    // Telegram ограничивает сообщение 4096 символами; режем по границе UTF-8
    size_t n = std::min<size_t>(text.size(), 4000);
    while (n < text.size() && n > 0 && (text[n] & 0xC0) == 0x80) n--;
    string button = APP.rfind("https://", 0) == 0
        ? "{\"text\":\"Открыть Taskup\",\"web_app\":{\"url\":" + quote(APP + "/miniapp") + "}}"
        : "{\"text\":\"Открыть Taskup\",\"url\":" + quote(APP + "/miniapp") + "}";
    http("POST", TG + "/sendMessage", "{\"chat_id\":" + chat + ",\"text\":" + quote(text.substr(0, n)) +
         ",\"reply_markup\":{\"inline_keyboard\":[[" + button + "]]}}");
}

static void puller(Redis& db) {
    string offset;
    while (true) {
        try {
            if (offset.empty()) offset = db.get("tg:offset");
            auto r = http("GET", TG + "/getUpdates?timeout=30&offset=" + (offset.empty() ? "0" : offset));
            Json j = parseJson(r.body);
            if (j["ok"].str() != "true") {
                std::cerr << "getUpdates: " << r.status << std::endl;
                pause_ms(5000);
                continue;
            }
            for (auto& u : j["result"].a) {
                const Json& m = u["message"];
                // только личные чаты: в группе чужие люди действовали бы от вашего имени
                if (m["chat"]["type"].str() == "private")
                    db.cmd({"LPUSH", "tg:queue",
                            "{\"chat\":" + m["chat"]["id"].str() + ",\"text\":" + quote(m["text"].str()) + "}"});
                offset = std::to_string(u["update_id"].num() + 1);
                db.cmd({"SET", "tg:offset", offset});
            }
            if (j["result"].a.empty()) pause_ms(300);
        } catch (const std::exception& e) {
            std::cerr << "puller: " << e.what() << std::endl;
            pause_ms(3000);
        }
    }
}

// Блокировка чата: refresh-токен одноразовый, две копии бота не должны обновлять его разом.
struct Lock {
    Redis& db;
    string key;
    Lock(Redis& d, const string& chat) : db(d), key("tg:lock:" + chat) {
        for (int i = 0; i < 100; i++) {
            if (!db.cmd({"SET", key, "1", "NX", "PX", "60000"}).empty()) return;
            pause_ms(100);
        }
        throw std::runtime_error("чат занят");
    }
    ~Lock() { try { db.cmd({"DEL", key}); } catch (...) {} }
};

static void saveTokens(Redis& db, const string& chat, const Json& t) {
    const string ttl = "2592000";
    db.cmd({"SET", "tg:refresh:" + chat, t["refresh_token"].str(), "EX", ttl});
    db.cmd({"SET", "tg:access:" + chat, t["access_token"].str(), "EX", "270"});
}

static string token(Redis& db, const string& chat) {
    string access = db.get("tg:access:" + chat);
    if (!access.empty()) return access;
    string refresh = db.get("tg:refresh:" + chat);
    if (refresh.empty()) return "";
    auto r = oauth("/oauth2/token", "grant_type=refresh_token&resource=urn:core:internal&refresh_token=" + urlencode(refresh));
    if (r.status != 200) {
        if (parseJson(r.body)["error"].str() == "invalid_grant") db.cmd({"DEL", "tg:refresh:" + chat});
        return "";
    }
    Json t = parseJson(r.body);
    saveTokens(db, chat, t);
    return t["access_token"].str();
}

static void login(Redis& db, const string& chat) {
    auto r = oauth("/oauth2/device/authorize", "scope=core:read:write");
    if (r.status != 200) return say(chat, "Сервер авторизации недоступен");
    Json d = parseJson(r.body);
    db.cmd({"SET", "tg:device:" + chat, d["device_code"].str(), "EX", "600"});
    db.cmd({"SADD", "tg:pending", chat});
    say(chat, "Откройте ссылку и подтвердите вход:\n" + d["verification_uri_complete"].str() +
              "\nКод: " + d["user_code"].str());
}

static void checkLogins(Redis& db) {
    for (auto& chat : db.cmd({"SMEMBERS", "tg:pending"})) {
        // не чаще раза в 5 секунд на чат, даже если копий бота несколько
        if (db.cmd({"SET", "tg:poll:" + chat, "1", "NX", "EX", "5"}).empty()) continue;
        string code = db.get("tg:device:" + chat);
        if (code.empty()) { db.cmd({"SREM", "tg:pending", chat}); continue; }
        auto r = oauth("/oauth2/token", "grant_type=urn:ietf:params:oauth:grant-type:device_code&device_code=" + urlencode(code));
        Json t = parseJson(r.body);
        if (r.status != 200 && t["error"].str() == "authorization_pending") continue;
        db.cmd({"SREM", "tg:pending", chat});
        db.cmd({"DEL", "tg:device:" + chat});
        if (r.status == 200) {
            saveTokens(db, chat, t);
            db.cmd({"SADD", "tg:users", chat});
            say(chat, "Вход выполнен. Команда /projects покажет ваши проекты.");
        } else say(chat, "Вход не выполнен. Повторите /login");
    }
}

static const char* HELP =
    "Taskup\n/app - открыть мини-приложение\n/login - войти\n/projects - проекты\n/new Название - новый проект\n/board 1 - открыть проект\n"
    "/add 1 Текст - задача в колонку 1\n/move 3 2 - задачу 3 в колонку 2\n"
    "/due 3 2027-01-31 - срок задачи\n/logout - выйти";

// Запрос к ядру; при ошибке бросает исключение.
static Json core(const string& method, const string& path, const string& tok, const string& body = "") {
    auto r = http(method, CORE + path, body, "application/json", tok);
    if (r.status != 200) throw std::runtime_error("ядро ответило " + std::to_string(r.status));
    return parseJson(r.body);
}

// Периодическая сверка задач: новые и изменённые карточки отправляются в личный чат.
static void notifyChats(Redis& db) {
    static auto last = std::chrono::steady_clock::time_point{};
    auto now = std::chrono::steady_clock::now();
    if (last.time_since_epoch().count() && now - last < std::chrono::seconds(std::stoi(env("NOTIFY_SEC", "60")))) return;
    last = now;
    for (const auto& chat : db.cmd({"SMEMBERS", "tg:users"})) {
        try {
            string tok = token(db, chat);
            if (tok.empty()) continue;
            Json projects = core("GET", "/projects", tok);
            string readyKey = "tg:notify:ready:" + chat;
            bool ready = db.get(readyKey) == "1";
            for (const auto& item : projects.a) {
                string pid = item["id"].str();
                // один HGETALL на проект вместо GET на каждую карточку
                string key = "tg:notify:" + chat + ":" + pid;
                auto flat = db.cmd({"HGETALL", key});
                std::map<string, string> seen;
                for (size_t i = 0; i + 1 < flat.size(); i += 2) seen[flat[i]] = flat[i + 1];
                Json p = core("GET", "/projects/" + pid, tok);
                for (const auto& c : p["cards"].a) {
                    string cid = c["id"].str();
                    string state = c["title"].str() + "|" + c["description"].str() + "|" +
                                   c["column_id"].str() + "|" + c["due"].str();
                    for (const auto& a : c["assignees"].a) state += "|" + a.str();
                    string prev = seen[cid];
                    if (!prev.empty() && prev != state && ready) {
                        string status;
                        for (const auto& col : p["columns"].a)
                            if (col["id"].str() == c["column_id"].str()) status = col["title"].str();
                        say(chat, "✏️ Задача изменена в проекте «" + p["name"].str() + "»: " +
                                  c["title"].str() + (status.empty() ? "" : "\nСтатус: " + status));
                    } else if (prev.empty() && ready) {
                        say(chat, "🆕 Новая задача в проекте «" + p["name"].str() + "»: " + c["title"].str());
                    }
                    if (prev != state) db.cmd({"HSET", key, cid, state});
                }
            }
            if (!ready) db.cmd({"SET", readyKey, "1", "EX", "2592000"});
        } catch (const std::exception& e) {
            std::cerr << "notifications: " << e.what() << std::endl;
        }
    }
}

// Номер из команды -> id из сохранённого списка.
static string pick(Redis& db, const string& key, const string& number) {
    if (number.empty() || number.size() > 4 || number.find_first_not_of("0123456789") != string::npos) return "";
    int n = std::stoi(number);
    if (n < 1) return "";
    auto r = db.cmd({"LINDEX", key, std::to_string(n - 1)});
    return r.empty() ? "" : r[0];
}

static void remember(Redis& db, const string& key, const std::vector<Json>& items) {
    db.cmd({"DEL", key});
    for (auto& x : items) db.cmd({"RPUSH", key, x["id"].str()});
}

static void showBoard(Redis& db, const string& chat, const string& pid, const string& tok) {
    Json p = core("GET", "/projects/" + pid, tok);
    string out = "📋 " + p["name"].str() + "\n";
    std::vector<Json> ordered;
    int c = 0;
    for (auto& col : p["columns"].a) {
        out += "\n" + std::to_string(++c) + ". " + col["title"].str() + "\n";
        for (auto& card : p["cards"].a) {
            if (card["column_id"].str() != col["id"].str()) continue;
            ordered.push_back(card);
            out += "   #" + std::to_string(ordered.size()) + " " + card["title"].str();
            if (!card["due"].str().empty()) out += " (до " + card["due"].str() + ")";
            out += "\n";
        }
    }
    db.cmd({"SET", "tg:project:" + chat, pid});
    remember(db, "tg:columns:" + chat, p["columns"].a);
    remember(db, "tg:cards:" + chat, ordered);
    say(chat, out);
}

static void handle(Redis& db, const string& chat, const string& text) {
    size_t sp = text.find(' ');
    string cmd = text.substr(0, sp), rest = sp == string::npos ? "" : text.substr(sp + 1);
    if (cmd == "/start" || cmd == "/help") return say(chat, HELP);
    if (cmd == "/app") return say(chat, "Откройте мини-приложение кнопкой ниже.");
    Lock lock(db, chat);
    if (cmd == "/login") return login(db, chat);
    if (cmd == "/logout") {
        for (const char* k : {"tg:access:", "tg:refresh:", "tg:project:", "tg:projects:", "tg:columns:", "tg:cards:"})
            db.cmd({"DEL", k + chat});
        return say(chat, "Вы вышли");
    }
    string tok = token(db, chat);
    if (tok.empty()) return say(chat, "Сначала войдите: /login");

    if (cmd == "/projects") {
        Json list = core("GET", "/projects", tok);
        remember(db, "tg:projects:" + chat, list.a);
        string out = list.a.empty() ? "Проектов нет. /new Название" : "Проекты:\n";
        for (size_t i = 0; i < list.a.size(); i++) out += std::to_string(i + 1) + ". " + list.a[i]["name"].str() + "\n";
        return say(chat, out);
    }
    if (cmd == "/new" && !rest.empty()) {
        Json p = core("POST", "/projects", tok, "{\"name\":" + quote(rest) + "}");
        return showBoard(db, chat, p["id"].str(), tok);
    }
    if (cmd == "/board") {
        string pid = rest.empty() ? db.get("tg:project:" + chat) : pick(db, "tg:projects:" + chat, rest);
        if (pid.empty()) return say(chat, "Сначала /projects, затем /board номер");
        return showBoard(db, chat, pid, tok);
    }
    string pid = db.get("tg:project:" + chat);
    size_t s2 = rest.find(' ');
    string first = rest.substr(0, s2), tail = s2 == string::npos ? "" : rest.substr(s2 + 1);
    if (!pid.empty() && !tail.empty()) {
        string base = "/projects/" + pid + "/cards";
        if (cmd == "/add") {
            string col = pick(db, "tg:columns:" + chat, first);
            if (!col.empty()) {
                core("POST", base, tok, "{\"column_id\":" + quote(col) + ",\"title\":" + quote(tail) + "}");
                return showBoard(db, chat, pid, tok);
            }
        }
        if (cmd == "/move" || cmd == "/due") {
            string card = pick(db, "tg:cards:" + chat, first);
            string value = cmd == "/move" ? pick(db, "tg:columns:" + chat, tail) : tail;
            if (!card.empty() && !value.empty()) {
                string field = cmd == "/move" ? "column_id" : "due";
                core("PATCH", base + "/" + card, tok, "{" + quote(field) + ":" + quote(value) + "}");
                return showBoard(db, chat, pid, tok);
            }
        }
    }
    say(chat, HELP);
}

static void worker(Redis& db) {
    while (true) {
        try {
            checkLogins(db);
            notifyChats(db);
            auto item = db.cmd({"BRPOP", "tg:queue", env("BRPOP_SEC", "2")});
            if (item.size() < 2) continue;
            Json m = parseJson(item[1]);
            string chat = m["chat"].str();
            try {
                handle(db, chat, m["text"].str());
            } catch (const std::exception& e) {
                std::cerr << "handle: " << e.what() << std::endl;
                say(chat, "Не получилось выполнить команду. Проверьте данные и права доступа.");
            }
        } catch (const std::exception& e) {
            std::cerr << "worker: " << e.what() << std::endl;
            pause_ms(2000);
        }
    }
}

// Постоянная кнопка слева от поля ввода, открывающая мини-апп. Telegram принимает только https.
static void setMenuButton() {
    if (APP.rfind("https://", 0) != 0) return;
    try {
        auto r = http("POST", TG + "/setChatMenuButton",
                      "{\"menu_button\":{\"type\":\"web_app\",\"text\":\"Taskup\",\"web_app\":{\"url\":" +
                          quote(APP + "/miniapp") + "}}}");
        if (r.status != 200) std::cerr << "setChatMenuButton: статус " << r.status << std::endl;
    } catch (const std::exception& e) {
        std::cerr << "setChatMenuButton: " << e.what() << std::endl;
    }
}

int main(int argc, char** argv) {
    string mode = argc > 1 ? argv[1] : "";
    if (env("TG_TOKEN", "").empty()) {
        std::cerr << "TG_TOKEN не задан, Telegram-клиент не запущен" << std::endl;
        return 0;
    }
    if (mode == "puller" || mode == "all") setMenuButton();
    Redis db(env("REDIS_ADDR", "localhost:6379"));
    if (mode == "all") {  // оба цикла в одном контейнере; у каждого своё соединение
        std::thread([] {
            Redis own(env("REDIS_ADDR", "localhost:6379"));
            puller(own);
        }).detach();
        worker(db);
    } else if (mode == "puller") puller(db);
    else if (mode == "worker") worker(db);
    else std::cerr << "использование: bot puller|worker|all" << std::endl;
    return 1;
}
