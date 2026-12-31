// Клиенты OAuth: встроенные, зарегистрированные (AUT-08..12) и CIMD (AUT-01.1).
package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"syscall"
	"time"

	"taskup/internal/kit"
)

var allGrants = []string{grantCode, grantRefresh, grantDevice, grantExchange}
var allScopes = []string{"core:read:write", "mcp:read:write", "admin:read:write"}

// registered - запись клиента в базе. Секрет хранится только в виде хэша.
type registered struct {
	ID          string   `json:"client_id"`
	Name        string   `json:"client_name"`
	Type        string   `json:"client_type"`
	SecretHash  string   `json:"client_secret_hash,omitempty"`
	Description string   `json:"description"`
	Redirects   []string `json:"redirect_uris"`
	Grants      []string `json:"grant_types"`
	Responses   []string `json:"response_types"`
	Scopes      []string `json:"allowed_scopes"`
	AuthMethod  string   `json:"token_endpoint_auth_method"`
	Active      bool     `json:"active"`
	CreatedAt   int64    `json:"created_at"`
	UpdatedAt   int64    `json:"updated_at"`
}

// client определяет тип клиента по client_id.
func (s *server) client(id string) (oauthClient, bool) {
	if c, ok := s.clients[id]; ok {
		return c, true
	}
	if strings.HasPrefix(id, "https://") {
		return s.cimd(id)
	}
	var r registered
	if id == "" || len(id) > 128 || !kit.Load(s.db, "client:"+id, &r) || !r.Active {
		return oauthClient{}, false
	}
	return oauthClient{ID: r.ID, Name: r.Name, SecretHash: r.SecretHash, Redirects: r.Redirects,
		Grants: r.Grants, Scopes: r.Scopes, Consent: true}, true
}

func loopback(host string) bool { return host == "localhost" || host == "127.0.0.1" }

func validRedirect(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Fragment != "" || u.User != nil {
		return false
	}
	return u.Scheme == "https" || (u.Scheme == "http" && loopback(u.Hostname()))
}

// redirectAllowed: совпадение побайтово, для loopback порт может быть любым.
func redirectAllowed(list []string, got string) bool {
	if slices.Contains(list, got) {
		return true
	}
	g, err := url.Parse(got)
	if err != nil || g.Scheme != "http" || !loopback(g.Hostname()) || g.User != nil || g.Fragment != "" {
		return false
	}
	return slices.ContainsFunc(list, func(raw string) bool {
		u, err := url.Parse(raw)
		return err == nil && u.Scheme == "http" && u.Hostname() == g.Hostname() && u.Path == g.Path && u.RawQuery == g.RawQuery
	})
}

// cimdHTTP не ходит во внутреннюю сеть (защита от SSRF) и не следует редиректам.
var cimdHTTP = &http.Client{
	Timeout:       5 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	Transport: &http.Transport{DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
		d := net.Dialer{Timeout: 3 * time.Second, Control: func(_, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			ip := net.ParseIP(host)
			if err != nil || ip == nil || !ip.IsGlobalUnicast() || ip.IsPrivate() {
				return errors.New("адрес запрещён")
			}
			return nil
		}}
		return d.DialContext(ctx, network, addr)
	}},
}

// unique проверяет непустой список без повторов.
func unique(list []string) bool {
	seen := map[string]bool{}
	for _, v := range list {
		if seen[v] {
			return false
		}
		seen[v] = true
	}
	return len(list) > 0
}

func subset(list, of []string) bool {
	return !slices.ContainsFunc(list, func(v string) bool { return !slices.Contains(of, v) })
}

// cimd загружает документ с метаданными клиента; на сервере он не хранится.
func (s *server) cimd(id string) (oauthClient, bool) {
	none := oauthClient{}
	u, err := url.Parse(id)
	if err != nil || u.Scheme != "https" || u.Host == "" || len(u.Path) < 2 || u.Fragment != "" ||
		strings.Contains(id, "#") || u.User != nil || u.RawQuery != "" || u.ForceQuery {
		return none, false
	}
	resp, err := cimdHTTP.Get(id)
	if err != nil {
		return none, false
	}
	defer resp.Body.Close()
	ct, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if resp.StatusCode != 200 || (ct != "application/json" && !strings.HasSuffix(ct, "+json")) {
		return none, false
	}
	var doc struct {
		ID         string   `json:"client_id"`
		Name       string   `json:"client_name"`
		Redirects  []string `json:"redirect_uris"`
		Grants     []string `json:"grant_types"`
		Responses  []string `json:"response_types"`
		Scope      string   `json:"scope"`
		AuthMethod *string  `json:"token_endpoint_auth_method"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&doc) != nil {
		return none, false
	}
	if doc.Grants == nil {
		doc.Grants = []string{grantCode}
	}
	if doc.Responses == nil {
		doc.Responses = []string{"code"}
	}
	if doc.ID != id || doc.Name == "" || !unique(doc.Redirects) || !unique(doc.Grants) ||
		!unique(doc.Responses) || !slices.Contains(doc.Responses, "code") ||
		!subset(doc.Grants, allGrants) || !slices.Contains(doc.Grants, grantCode) ||
		(doc.AuthMethod != nil && *doc.AuthMethod != "none") {
		return none, false
	}
	for _, r := range doc.Redirects {
		if !validRedirect(r) {
			return none, false
		}
	}
	// стороннему приложению доступен только MCP
	grants := slices.DeleteFunc(doc.Grants, func(g string) bool { return g == grantExchange })
	return oauthClient{ID: id, Name: doc.Name, Redirects: doc.Redirects, Grants: grants,
		Scopes: []string{"mcp:read:write"}, Consent: true}, true
}

// --- Администрирование клиентов ---

func describe(w http.ResponseWriter, code int, msg string) {
	kit.JSON(w, code, map[string]string{"error_description": msg})
}

// public убирает хэш секрета из ответа и при необходимости добавляет сам секрет.
func public(r registered, secret string) map[string]any {
	r.SecretHash = ""
	b, _ := json.Marshal(r)
	out := map[string]any{}
	json.Unmarshal(b, &out)
	if secret != "" {
		out["client_secret"] = secret
	}
	return out
}

func readJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	ct, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if ct != "application/json" {
		describe(w, 415, "Ожидается application/json")
		return false
	}
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
	d.DisallowUnknownFields() // неизменяемые и неизвестные поля запрещены
	if d.Decode(v) != nil || d.Decode(&struct{}{}) != io.EOF {
		describe(w, 400, "Некорректный JSON или неизвестное поле")
		return false
	}
	return true
}

type clientInput struct {
	Name        *string         `json:"client_name"`
	Type        *string         `json:"client_type"`
	Redirects   *[]string       `json:"redirect_uris"`
	Grants      *[]string       `json:"grant_types"`
	Scopes      *[]string       `json:"allowed_scopes"`
	Description json.RawMessage `json:"description"`
	Active      *bool           `json:"active"`
}

// apply переносит переданные поля в запись и проверяет результат.
func (in clientInput) apply(c *registered) string {
	if in.Name != nil {
		c.Name = strings.TrimSpace(*in.Name)
	}
	if in.Redirects != nil {
		c.Redirects = *in.Redirects
	}
	if in.Grants != nil {
		c.Grants = *in.Grants
	}
	if in.Scopes != nil {
		c.Scopes = *in.Scopes
	}
	if in.Active != nil {
		c.Active = *in.Active
	}
	if in.Description != nil {
		c.Description = ""
		if json.Unmarshal(in.Description, &c.Description) != nil {
			return "description должен быть строкой"
		}
	}
	switch {
	case c.Name == "":
		return "client_name обязателен"
	case !unique(c.Redirects):
		return "redirect_uris: нужен непустой список без повторов"
	case slices.ContainsFunc(c.Redirects, func(r string) bool { return !validRedirect(r) }):
		return "redirect_uris: разрешены https, а http только для 127.0.0.1 и localhost"
	case !unique(c.Grants) || !subset(c.Grants, allGrants):
		return "grant_types: нужен непустой список без повторов из поддерживаемых значений"
	case slices.Contains(c.Grants, grantRefresh) && !slices.Contains(c.Grants, grantCode):
		return "refresh_token требует authorization_code"
	case !unique(c.Scopes) || !subset(c.Scopes, allScopes):
		return "allowed_scopes: нужен непустой список без повторов из известных scope"
	}
	return ""
}

func (s *server) createClient(w http.ResponseWriter, r *http.Request) {
	var in clientInput
	if !s.admin(w, r) || !readJSON(w, r, &in) {
		return
	}
	if in.Type == nil || (*in.Type != "confidential" && *in.Type != "public") || in.Active != nil {
		describe(w, 400, "client_type должен быть confidential или public; active не задаётся")
		return
	}
	now := time.Now().Unix()
	c := registered{ID: kit.Random(32), Type: *in.Type, Responses: []string{"code"}, AuthMethod: "none",
		Active: true, CreatedAt: now, UpdatedAt: now}
	if msg := in.apply(&c); msg != "" {
		describe(w, 400, msg)
		return
	}
	secret := ""
	if c.Type == "confidential" {
		secret = kit.Random(32)
		c.SecretHash, c.AuthMethod = kit.Hash(secret), "client_secret_post"
	}
	err := kit.Save(s.db, "client:"+c.ID, c, 0)
	if err == nil {
		_, err = s.db.Do("SADD", "clients", c.ID)
	}
	if err != nil {
		describe(w, 500, "Ошибка базы данных")
		return
	}
	kit.JSON(w, 201, public(c, secret))
}

func (s *server) listClients(w http.ResponseWriter, r *http.Request) {
	if !s.admin(w, r) {
		return
	}
	ids, err := s.db.Members("clients")
	if err != nil {
		describe(w, 500, "Ошибка базы данных")
		return
	}
	slices.Sort(ids)
	out := []map[string]any{}
	for _, id := range ids {
		var c registered
		if kit.Load(s.db, "client:"+id, &c) {
			out = append(out, public(c, ""))
		}
	}
	kit.JSON(w, 200, out)
}

// found проверяет права администратора и загружает клиента из пути.
func (s *server) found(w http.ResponseWriter, r *http.Request) (c registered, ok bool) {
	if !s.admin(w, r) {
		return c, false
	}
	if !kit.Load(s.db, "client:"+r.PathValue("id"), &c) {
		describe(w, 404, "Клиент не найден")
		return c, false
	}
	return c, true
}

func (s *server) getClient(w http.ResponseWriter, r *http.Request) {
	if c, ok := s.found(w, r); ok {
		kit.JSON(w, 200, public(c, ""))
	}
}

func (s *server) patchClient(w http.ResponseWriter, r *http.Request) {
	c, ok := s.found(w, r)
	var in clientInput
	if !ok || !readJSON(w, r, &in) {
		return
	}
	if in.Type != nil {
		describe(w, 400, "client_type нельзя изменить")
		return
	}
	if in.Name == nil && in.Redirects == nil && in.Grants == nil && in.Scopes == nil &&
		in.Active == nil && in.Description == nil {
		describe(w, 400, "Тело запроса не содержит полей для изменения")
		return
	}
	if msg := in.apply(&c); msg != "" {
		describe(w, 400, msg)
		return
	}
	s.store(w, c, public(c, ""))
}

func (s *server) newSecret(w http.ResponseWriter, r *http.Request) {
	c, ok := s.found(w, r)
	if !ok {
		return
	}
	if n, _ := io.Copy(io.Discard, io.LimitReader(r.Body, 1)); n != 0 {
		describe(w, 415, "Тело запроса не поддерживается")
		return
	}
	if c.Type == "public" {
		describe(w, 403, "У публичного клиента нет секрета")
		return
	}
	secret := kit.Random(32)
	c.SecretHash = kit.Hash(secret)
	s.store(w, c, map[string]any{"client_id": c.ID, "client_secret": secret})
}

func (s *server) store(w http.ResponseWriter, c registered, reply map[string]any) {
	c.UpdatedAt = time.Now().Unix()
	if _, ok := reply["updated_at"]; ok {
		reply["updated_at"] = c.UpdatedAt
	}
	if kit.Save(s.db, "client:"+c.ID, c, 0) != nil {
		describe(w, 500, "Ошибка базы данных")
		return
	}
	kit.JSON(w, 200, reply)
}
