// Минимальный разбор и формирование JSON.
#pragma once
#include <map>
#include <stdexcept>
#include <string>
#include <vector>

struct Json {
    enum Type { Null, Bool, Number, String, Array, Object } type = Null;
    std::string s;  // строка, число или true/false
    std::vector<Json> a;
    std::map<std::string, Json> o;

    const Json& operator[](const std::string& k) const {
        static const Json empty;
        auto it = o.find(k);
        return it == o.end() ? empty : it->second;
    }
    std::string str() const { return s; }
    long long num() const { return type == Number ? std::stoll(s) : 0; }
};

inline std::string quote(const std::string& s) {
    static const char* hex = "0123456789abcdef";
    std::string r = "\"";
    for (unsigned char c : s) {
        if (c == '"' || c == '\\') { r += '\\'; r += c; }
        else if (c < 32) { r += "\\u00"; r += hex[c >> 4]; r += hex[c & 15]; }
        else r += c;
    }
    return r + "\"";
}

class JsonParser {
    const std::string& t;
    size_t i = 0;
    int depth = 0;
    char peek() {
        while (i < t.size() && std::string(" \t\r\n").find(t[i]) != std::string::npos) i++;
        if (i >= t.size()) throw std::runtime_error("json: конец данных");
        return t[i];
    }
    unsigned hex4() {
        if (i + 4 > t.size()) throw std::runtime_error("json: \\u");
        unsigned v = std::stoul(t.substr(i, 4), nullptr, 16);
        i += 4;
        return v;
    }
    static void utf8(std::string& r, unsigned c) {
        if (c < 0x80) r += char(c);
        else if (c < 0x800) { r += char(0xC0 | c >> 6); r += char(0x80 | (c & 63)); }
        else if (c < 0x10000) { r += char(0xE0 | c >> 12); r += char(0x80 | (c >> 6 & 63)); r += char(0x80 | (c & 63)); }
        else { r += char(0xF0 | c >> 18); r += char(0x80 | (c >> 12 & 63)); r += char(0x80 | (c >> 6 & 63)); r += char(0x80 | (c & 63)); }
    }
    std::string string() {
        std::string r;
        i++;
        while (i < t.size() && t[i] != '"') {
            char c = t[i++];
            if (c != '\\') { r += c; continue; }
            if (i >= t.size()) break;
            char e = t[i++];
            if (e == 'n') r += '\n';
            else if (e == 't') r += '\t';
            else if (e == 'r') r += '\r';
            else if (e == 'b') r += '\b';
            else if (e == 'f') r += '\f';
            else if (e == 'u') {
                unsigned u = hex4();
                if (u >= 0xD800 && u < 0xDC00 && t.compare(i, 2, "\\u") == 0) {
                    i += 2;
                    u = 0x10000 + ((u - 0xD800) << 10) + (hex4() - 0xDC00);
                }
                utf8(r, u);
            } else r += e;
        }
        if (i >= t.size()) throw std::runtime_error("json: строка");
        i++;
        return r;
    }

public:
    explicit JsonParser(const std::string& text) : t(text) {}
    Json value() {
        if (++depth > 64) throw std::runtime_error("json: слишком глубоко");
        Json v;
        char c = peek();
        if (c == '{') {
            v.type = Json::Object;
            i++;
            while (peek() != '}') {
                std::string k = string();
                if (peek() != ':') throw std::runtime_error("json: ':'");
                i++;
                v.o[k] = value();
                if (peek() == ',') i++;
            }
            i++;
        } else if (c == '[') {
            v.type = Json::Array;
            i++;
            while (peek() != ']') {
                v.a.push_back(value());
                if (peek() == ',') i++;
            }
            i++;
        } else if (c == '"') {
            v.type = Json::String;
            v.s = string();
        } else {
            size_t start = i;
            while (i < t.size() && std::string(",]} \t\r\n").find(t[i]) == std::string::npos) i++;
            v.s = t.substr(start, i - start);
            if (v.s.empty()) throw std::runtime_error("json: значение");
            if (v.s == "true" || v.s == "false") v.type = Json::Bool;
            else if (v.s == "null") v.s.clear();
            else v.type = Json::Number;
        }
        depth--;
        return v;
    }
};

inline Json parseJson(const std::string& s) { return JsonParser(s).value(); }
