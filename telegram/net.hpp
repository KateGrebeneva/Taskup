// TCP, HTTP(S) через OpenSSL и клиент Redis.
#pragma once
#include <netdb.h>
#include <openssl/ssl.h>
#include <openssl/x509v3.h>
#include <sys/socket.h>
#include <unistd.h>

#include <memory>
#include <stdexcept>
#include <string>
#include <vector>

struct Socket {
    int fd = -1;
    Socket(const std::string& host, const std::string& port, int timeout) {
        addrinfo hints{}, *list = nullptr;
        hints.ai_socktype = SOCK_STREAM;
        if (getaddrinfo(host.c_str(), port.c_str(), &hints, &list) != 0)
            throw std::runtime_error("не найден хост " + host);
        for (auto* a = list; a; a = a->ai_next) {
            fd = socket(a->ai_family, a->ai_socktype, a->ai_protocol);
            if (fd < 0) continue;
            timeval tv{timeout, 0};
            setsockopt(fd, SOL_SOCKET, SO_RCVTIMEO, &tv, sizeof tv);
            setsockopt(fd, SOL_SOCKET, SO_SNDTIMEO, &tv, sizeof tv);
            if (connect(fd, a->ai_addr, a->ai_addrlen) == 0) break;
            close(fd);
            fd = -1;
        }
        freeaddrinfo(list);
        if (fd < 0) throw std::runtime_error("нет соединения с " + host);
    }
    ~Socket() { if (fd >= 0) close(fd); }
    Socket(const Socket&) = delete;
};

struct Response { int status; std::string body; };

// HTTP/1.0: сервер закрывает соединение после ответа и не использует chunked.
inline Response http(const std::string& method, const std::string& url, const std::string& body = "",
                     const std::string& type = "application/json", const std::string& bearer = "") {
    bool tls = url.rfind("https://", 0) == 0;
    size_t start = url.find("//") + 2, slash = url.find('/', start);
    std::string host = url.substr(start, slash - start);
    std::string path = slash == std::string::npos ? "/" : url.substr(slash);
    std::string name = host, port = tls ? "443" : "80";
    if (auto c = host.find(':'); c != std::string::npos) { name = host.substr(0, c); port = host.substr(c + 1); }

    Socket sock(name, port, 45);
    std::unique_ptr<SSL_CTX, decltype(&SSL_CTX_free)> ctx(nullptr, SSL_CTX_free);
    std::unique_ptr<SSL, decltype(&SSL_free)> ssl(nullptr, SSL_free);
    if (tls) {
        ctx.reset(SSL_CTX_new(TLS_client_method()));
        SSL_CTX_set_default_verify_paths(ctx.get());
        SSL_CTX_set_verify(ctx.get(), SSL_VERIFY_PEER, nullptr);  // проверяем сертификат
        ssl.reset(SSL_new(ctx.get()));
        SSL_set_fd(ssl.get(), sock.fd);
        SSL_set_tlsext_host_name(ssl.get(), name.c_str());
        SSL_set1_host(ssl.get(), name.c_str());
        if (SSL_connect(ssl.get()) != 1) throw std::runtime_error("ошибка TLS " + name);
    }
    std::string req = method + " " + path + " HTTP/1.0\r\nHost: " + host + "\r\nContent-Type: " + type +
                      "\r\nContent-Length: " + std::to_string(body.size()) + "\r\n";
    if (!bearer.empty()) req += "Authorization: Bearer " + bearer + "\r\n";
    req += "\r\n" + body;
    for (size_t sent = 0; sent < req.size();) {
        int n = tls ? SSL_write(ssl.get(), req.data() + sent, int(req.size() - sent))
                    : int(send(sock.fd, req.data() + sent, req.size() - sent, MSG_NOSIGNAL));
        if (n <= 0) throw std::runtime_error("ошибка отправки");
        sent += n;
    }
    std::string res;
    char buf[8192];
    while (true) {
        int n = tls ? SSL_read(ssl.get(), buf, sizeof buf) : int(recv(sock.fd, buf, sizeof buf, 0));
        if (n <= 0) break;
        res.append(buf, n);
        if (res.size() > (16u << 20)) throw std::runtime_error("слишком большой ответ");
    }
    size_t head = res.find("\r\n\r\n");
    if (head == std::string::npos || res.size() < 12) throw std::runtime_error("пустой ответ");
    return {std::stoi(res.substr(9, 3)), res.substr(head + 4)};
}

class Redis {
    std::string host, port;
    std::unique_ptr<Socket> sock;
    std::string buf, user, pass;
    bool tls = false;
    std::unique_ptr<SSL_CTX, decltype(&SSL_CTX_free)> ctx{nullptr, SSL_CTX_free};
    std::unique_ptr<SSL, decltype(&SSL_free)> ssl{nullptr, SSL_free};

    void open() {
        buf.clear();
        ssl.reset();
        sock = std::make_unique<Socket>(host, port, 45);  // дольше, чем ждёт BRPOP
        if (tls) {
            ctx.reset(SSL_CTX_new(TLS_client_method()));
            SSL_CTX_set_default_verify_paths(ctx.get());
            SSL_CTX_set_verify(ctx.get(), SSL_VERIFY_PEER, nullptr);
            ssl.reset(SSL_new(ctx.get()));
            SSL_set_fd(ssl.get(), sock->fd);
            SSL_set_tlsext_host_name(ssl.get(), host.c_str());
            SSL_set1_host(ssl.get(), host.c_str());
            if (SSL_connect(ssl.get()) != 1) throw std::runtime_error("redis: ошибка TLS");
        }
        if (!pass.empty()) {
            if (user.empty()) roundtrip({"AUTH", pass});
            else roundtrip({"AUTH", user, pass});
        }
    }
    std::vector<std::string> roundtrip(const std::vector<std::string>& args) {
        std::string req = "*" + std::to_string(args.size()) + "\r\n";
        for (auto& a : args) req += "$" + std::to_string(a.size()) + "\r\n" + a + "\r\n";
        for (size_t sent = 0; sent < req.size();) {
            ssize_t n = tls ? SSL_write(ssl.get(), req.data() + sent, int(req.size() - sent))
                            : send(sock->fd, req.data() + sent, req.size() - sent, MSG_NOSIGNAL);
            if (n <= 0) throw std::runtime_error("redis: ошибка отправки");
            sent += n;
        }
        return reply();
    }

    void fill() {
        char tmp[4096];
        ssize_t n = tls ? SSL_read(ssl.get(), tmp, sizeof tmp) : recv(sock->fd, tmp, sizeof tmp, 0);
        if (n <= 0) throw std::runtime_error("redis: соединение потеряно");
        buf.append(tmp, n);
    }
    std::string line() {
        size_t p;
        while ((p = buf.find("\r\n")) == std::string::npos) fill();
        std::string l = buf.substr(0, p);
        buf.erase(0, p + 2);
        return l;
    }
    // Ответ в виде списка строк; пустой список - nil.
    std::vector<std::string> reply() {
        std::string l = line();
        char t = l.at(0);
        std::string rest = l.substr(1);
        if (t == '-') throw std::runtime_error("redis: " + rest);
        if (t == '+' || t == ':') return {rest};
        long n = std::stol(rest);
        if (n < 0) return {};
        if (t == '$') {
            while (buf.size() < size_t(n) + 2) fill();
            std::string v = buf.substr(0, n);
            buf.erase(0, n + 2);
            return {v};
        }
        std::vector<std::string> all;
        for (long i = 0; i < n; i++)
            for (auto& v : reply()) all.push_back(v);
        return all;
    }

public:
    // host:port или redis(s)://user:password@host:port
    Redis(std::string addr) {
        if (auto p = addr.find("://"); p != std::string::npos) {
            tls = addr.compare(0, p, "rediss") == 0;
            addr = addr.substr(p + 3);
            addr = addr.substr(0, addr.find('/'));
            if (auto at = addr.rfind('@'); at != std::string::npos) {
                std::string cred = addr.substr(0, at);
                addr = addr.substr(at + 1);
                auto colon = cred.find(':');
                user = cred.substr(0, colon);
                if (colon != std::string::npos) pass = cred.substr(colon + 1);
            }
        }
        host = addr.substr(0, addr.find(':'));
        port = addr.substr(addr.find(':') + 1);
    }
    std::vector<std::string> cmd(const std::vector<std::string>& args) {
        try {
            if (!sock) open();
            return roundtrip(args);
        } catch (...) {
            ssl.reset();
            sock.reset();  // в следующий раз подключимся заново
            throw;
        }
    }
    std::string get(const std::string& k) {
        auto r = cmd({"GET", k});
        return r.empty() ? "" : r[0];
    }
};
