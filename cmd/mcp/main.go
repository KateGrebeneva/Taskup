// MCP-сервер (Streamable HTTP, JSON-RPC) для ИИ-агентов.
package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"taskup/internal/kit"
	"taskup/internal/redis"
)

type srv struct {
	db                            *redis.Client
	app, authURL, coreURL, secret string
	keys                          *kit.JWKS
	hc                            *http.Client
}

type tool struct {
	Name, Desc, Method, Path string
	Args                     []string // обязательные аргументы
	Body                     []string // какие аргументы идут в тело запроса
}

var tools = []tool{
	{"list_projects", "Список проектов пользователя", "GET", "/projects", nil, nil},
	{"get_board", "Доска проекта: колонки, карточки, участники", "GET", "/projects/{project_id}", []string{"project_id"}, nil},
	{"create_project", "Создать проект", "POST", "/projects", []string{"name"}, []string{"name"}},
	{"create_card", "Создать задачу. due в формате ГГГГ-ММ-ДД", "POST", "/projects/{project_id}/cards",
		[]string{"project_id", "column_id", "title"}, []string{"column_id", "title", "description", "due"}},
	{"update_card", "Изменить или переместить задачу", "PATCH", "/projects/{project_id}/cards/{card_id}",
		[]string{"project_id", "card_id"}, []string{"column_id", "title", "description", "due"}},
}

// coreToken: downstream token exchange с кэшем в Redis.
func (s *srv) coreToken(subject string, exp int64) (string, bool) {
	key := "mcp_token:" + kit.Hash(subject)
	if t, err := s.db.Get(key); err == nil {
		return t, true
	}
	resp, err := s.hc.PostForm(s.authURL+"/oauth2/token", url.Values{
		"grant_type": {"urn:ietf:params:oauth:grant-type:token-exchange"},
		"client_id":  {"mcp-server"}, "client_secret": {s.secret}, "subject_token": {subject},
		"subject_token_type": {"urn:ietf:params:oauth:token-type:access_token"},
		"resource":           {"urn:core:internal"}})
	if err != nil {
		return "", false
	}
	defer resp.Body.Close()
	var t struct {
		AccessToken string `json:"access_token"`
	}
	if resp.StatusCode != 200 || json.NewDecoder(resp.Body).Decode(&t) != nil {
		return "", false
	}
	if ttl := time.Until(time.Unix(exp, 0)) - 10*time.Second; ttl > 0 {
		s.db.Set(key, t.AccessToken, ttl)
	}
	return t.AccessToken, true
}

func (s *srv) call(token, name string, args map[string]any) (string, bool) {
	for _, t := range tools {
		if t.Name != name {
			continue
		}
		path := t.Path
		for _, a := range t.Args {
			v, _ := args[a].(string)
			if v == "" || v == "." || v == ".." {
				return "Не задан аргумент " + a, false
			}
			path = strings.ReplaceAll(path, "{"+a+"}", url.PathEscape(v))
		}
		var body io.Reader
		if t.Body != nil {
			m := map[string]any{}
			for _, a := range t.Body {
				if v, ok := args[a]; ok {
					m[a] = v
				}
			}
			b, _ := json.Marshal(m)
			body = bytes.NewReader(b)
		}
		req, _ := http.NewRequest(t.Method, s.coreURL+path, body)
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		resp, err := s.hc.Do(req)
		if err != nil {
			return "Ядро недоступно", false
		}
		defer resp.Body.Close()
		out, _ := io.ReadAll(resp.Body)
		return string(out), resp.StatusCode == 200
	}
	return "Неизвестный инструмент", false
}

func schema(t tool) map[string]any {
	props := map[string]any{}
	for _, a := range append(append([]string{}, t.Args...), t.Body...) {
		props[a] = map[string]string{"type": "string"}
	}
	required := append([]string{}, t.Args...)
	return map[string]any{"name": t.Name, "description": t.Desc,
		"inputSchema": map[string]any{"type": "object", "properties": props, "required": required}}
}

func (s *srv) mcp(w http.ResponseWriter, r *http.Request) {
	if o := r.Header.Get("Origin"); o != "" && o != s.app {
		kit.Fail(w, 403, "forbidden")
		return
	}
	subject := kit.Bearer(r)
	c, err := kit.Verify(subject, s.app, s.keys.Key)
	if err != nil || c.Aud != s.app+"/mcp" || !c.Has("mcp:read:write") {
		w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="`+s.app+`/.well-known/oauth-protected-resource/mcp", scope="mcp:read:write"`)
		kit.Fail(w, 401, "invalid_token")
		return
	}
	var in struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		} `json:"params"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&in) != nil {
		kit.JSON(w, 400, map[string]any{"jsonrpc": "2.0", "id": nil, "error": map[string]any{"code": -32700, "message": "parse error"}})
		return
	}
	if in.ID == nil { // уведомление: ответ не нужен
		w.WriteHeader(202)
		return
	}
	var result any
	switch in.Method {
	case "initialize":
		result = map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{"tools": map[string]any{}},
			"serverInfo": map[string]string{"name": "taskup", "version": "1.0"}}
	case "ping":
		result = map[string]any{}
	case "tools/list":
		list := []any{}
		for _, t := range tools {
			list = append(list, schema(t))
		}
		result = map[string]any{"tools": list}
	case "tools/call":
		token, ok := s.coreToken(subject, c.Exp)
		text := "Не удалось получить токен"
		if ok {
			text, ok = s.call(token, in.Params.Name, in.Params.Arguments)
		}
		result = map[string]any{"content": []any{map[string]string{"type": "text", "text": text}}, "isError": !ok}
	default:
		kit.JSON(w, 200, map[string]any{"jsonrpc": "2.0", "id": in.ID, "error": map[string]any{"code": -32601, "message": "method not found"}})
		return
	}
	kit.JSON(w, 200, map[string]any{"jsonrpc": "2.0", "id": in.ID, "result": result})
}

func main() {
	auth := kit.Env("AUTH_URL", "http://localhost:8081")
	s := &srv{db: redis.New(kit.Env("REDIS_ADDR", "localhost:6379")),
		app:     strings.TrimRight(kit.Env("APP_URL", "http://localhost:8080"), "/"),
		authURL: auth, coreURL: kit.Env("CORE_URL", "http://localhost:8082"), secret: kit.Env("MCP_SECRET", ""),
		keys: &kit.JWKS{URL: auth + "/oauth2/jwks"}, hc: &http.Client{Timeout: 15 * time.Second}}
	m := http.NewServeMux()
	m.HandleFunc("POST /mcp", s.mcp)
	m.HandleFunc("GET /.well-known/oauth-protected-resource/mcp", func(w http.ResponseWriter, _ *http.Request) {
		kit.JSON(w, 200, map[string]any{"resource": s.app + "/mcp", "authorization_servers": []string{s.app},
			"scopes_supported": []string{"mcp:read:write"}})
	})
	kit.Serve(kit.Env("LISTEN", ":8084"), m)
}
