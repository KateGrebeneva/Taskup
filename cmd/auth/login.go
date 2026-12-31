// Authorization code flow, внешние провайдеры и device flow.
package main

import (
	"encoding/json"
	"html/template"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"taskup/internal/kit"
)

// loginState - состояние на время похода к внешнему провайдеру.
type loginState struct {
	Kind        string // "code" или "device"
	Provider    string
	Browser     string // хэш cookie: защищает от подмены браузера
	ClientID    string
	RedirectURI string
	Challenge   string
	Resource    string
	Scope       []string
	State       string
	UserCode    string
}

type codeData struct {
	loginState
	IdpUser identity
}

type identity struct{ Provider, ID, Name, Email string }

var page = template.Must(template.New("p").Parse(`<!doctype html><html lang="ru"><meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1"><title>{{.Title}} · Taskup</title>
<style>body{margin:0;min-height:100vh;display:grid;place-items:center;font:16px system-ui;background:#fffbe6;color:#081038}
main{background:#b2ea06;padding:36px;border-radius:32px;text-align:center;width:min(340px,86vw)}a{display:block;margin-top:12px;padding:12px;border-radius:10px;background:#081038;color:#fff;text-align:center;text-decoration:none}
input{width:90%;padding:10px;border-radius:8px;border:1px solid #ddd;margin-top:8px}b{letter-spacing:2px}</style>
<main><img src="/static/tapi.svg" alt="" width="110"><h2>{{.Title}}</h2><p>{{.Text}}</p>{{if .Code}}<p>Код: <b>{{.Code}}</b></p>{{end}}
{{if .Confirm}}<form method="post" action="{{.Action}}"><input type="hidden" name="ticket" value="{{.Confirm}}"><button style="width:100%;padding:12px;border:0;border-radius:10px;background:#081038;color:#fff;cursor:pointer">Разрешить доступ</button></form>{{end}}
{{range .Links}}<a href="{{.URL}}">{{.Name}}</a>{{end}}</main></html>`))

type link struct{ Name, URL string }

type pageData struct {
	Title, Text, Code, Confirm, Action string
	Links                              []link
}

func show(w http.ResponseWriter, code int, d pageData) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("X-Frame-Options", "DENY")
	w.WriteHeader(code)
	page.Execute(w, d)
}

// single возвращает параметр, только если он задан ровно один раз.
func single(v url.Values, name string) string {
	if len(v[name]) != 1 {
		return ""
	}
	return v[name][0]
}

func redirectWith(w http.ResponseWriter, r *http.Request, uri string, params map[string]string) {
	u, err := url.Parse(uri)
	if err != nil {
		kit.Fail(w, 400, "invalid_request")
		return
	}
	q := u.Query()
	for k, v := range params {
		if v != "" {
			q.Set(k, v)
		}
	}
	u.RawQuery = q.Encode()
	http.Redirect(w, r, u.String(), http.StatusFound)
}

func (s *server) authorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	cl, ok := s.client(single(q, "client_id"))
	uri := single(q, "redirect_uri")
	// пока не проверен redirect_uri, перенаправлять никуда нельзя
	if !ok || !redirectAllowed(cl.Redirects, uri) {
		show(w, 400, pageData{Title: "Ошибка", Text: "Некорректный client_id или redirect_uri"})
		return
	}
	state := single(q, "state")
	fail := func(e string) { redirectWith(w, r, uri, map[string]string{"error": e, "state": state}) }
	challenge := single(q, "code_challenge")
	switch {
	case single(q, "response_type") != "code":
		fail("unsupported_response_type")
		return
	case challenge == "" || single(q, "code_challenge_method") != "S256":
		fail("invalid_request")
		return
	case !slices.Contains(cl.Grants, grantCode):
		fail("unauthorized_client")
		return
	}
	resource := single(q, "resource")
	if !s.validResource(cl, resource) {
		fail("invalid_target")
		return
	}
	scope := strings.Fields(single(q, "scope"))
	if len(scope) == 0 {
		scope = []string{"core:read:write"}
		if resource != resCore {
			scope = []string{"mcp:read:write"}
		}
	}
	for _, sc := range scope {
		// scope должен соответствовать ресурсу
		if !slices.Contains(cl.Scopes, sc) || (sc == "mcp:read:write") != (resource != resCore) {
			fail("invalid_scope")
			return
		}
	}
	st := loginState{Kind: "code", ClientID: cl.ID, RedirectURI: uri, Challenge: challenge,
		Resource: resource, Scope: scope, State: state}
	s.chooseProvider(w, r, st, single(q, "idp_hint"))
}

func (s *server) validResource(cl oauthClient, res string) bool {
	if res == s.issuer+"/mcp" {
		return slices.Contains(cl.Scopes, "mcp:read:write")
	}
	return res == resCore && slices.Contains(cl.Scopes, "core:read:write")
}

// chooseProvider сохраняет состояние и отправляет на вход (или показывает выбор).
func (s *server) chooseProvider(w http.ResponseWriter, r *http.Request, st loginState, hint string) {
	id := kit.Random(32)
	browser := kit.Random(32)
	st.Browser = kit.Hash(browser)
	if err := kit.Save(s.db, "oauth2_login:"+id, st, 10*time.Minute); err != nil {
		kit.Fail(w, 503, "temporarily_unavailable")
		return
	}
	http.SetCookie(w, &http.Cookie{Name: "as_browser", Value: browser, Path: "/oauth2/", MaxAge: 600,
		HttpOnly: true, Secure: strings.HasPrefix(s.issuer, "https"), SameSite: http.SameSiteLaxMode})
	to := func(p string) string { return "/oauth2/login/" + p + "?id=" + id }
	if hint == "yandex" || hint == "github" {
		http.Redirect(w, r, to(hint), http.StatusFound)
		return
	}
	d := pageData{Title: "Вход", Text: "Выберите способ входа", Code: st.UserCode, Links: []link{
		{"Яндекс ID", to("yandex")}, {"GitHub", to("github")}}}
	if s.devMode {
		d.Links = append(d.Links, link{"Тестовый вход (dev)", to("dev")})
	}
	show(w, 200, d)
}

type provider struct{ authURL, tokenURL, userURL, scope, id, secret string }

func (s *server) provider(name string) (provider, bool) {
	var p provider
	switch name {
	case "yandex":
		p = provider{"https://oauth.yandex.ru/authorize", "https://oauth.yandex.ru/token",
			"https://login.yandex.ru/info?format=json", "login:info login:email",
			kit.Env("YANDEX_ID", ""), kit.Env("YANDEX_SECRET", "")}
	case "github":
		p = provider{"https://github.com/login/oauth/authorize", "https://github.com/login/oauth/access_token",
			"https://api.github.com/user", "read:user user:email",
			kit.Env("GITHUB_ID", ""), kit.Env("GITHUB_SECRET", "")}
	}
	return p, p.id != ""
}

func (s *server) providerLogin(w http.ResponseWriter, r *http.Request) {
	name, id := r.PathValue("provider"), r.URL.Query().Get("id")
	var st loginState
	if !kit.Load(s.db, "oauth2_login:"+id, &st) {
		show(w, 400, pageData{Title: "Ошибка", Text: "Сессия входа истекла"})
		return
	}
	st.Provider = name
	kit.Save(s.db, "oauth2_login:"+id, st, 10*time.Minute)
	if name == "dev" && s.devMode {
		base := "/oauth2/callback/dev?state=" + id + "&code="
		show(w, 200, pageData{Title: "Тестовый вход", Text: "Только для локальной проверки. Выберите пользователя.",
			Links: []link{{"Алиса (администратор)", base + "alice"}, {"Борис", base + "boris"}}})
		return
	}
	p, ok := s.provider(name)
	if !ok {
		show(w, 503, pageData{Title: "Не настроено", Text: "Для провайдера не заданы CLIENT_ID и SECRET в .env"})
		return
	}
	redirectWith(w, r, p.authURL, map[string]string{"response_type": "code", "client_id": p.id,
		"redirect_uri": s.issuer + "/oauth2/callback/" + name, "scope": p.scope, "state": id})
}

func (s *server) fetchIdentity(name, code string) (identity, bool) {
	if name == "dev" {
		names := map[string]string{"alice": "Алиса", "boris": "Борис"}
		return identity{"dev", code, names[code], code + "@dev.local"}, s.devMode && names[code] != ""
	}
	p, ok := s.provider(name)
	if !ok || code == "" {
		return identity{}, false
	}
	hc := &http.Client{Timeout: 10 * time.Second}
	form := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "client_id": {p.id},
		"client_secret": {p.secret}, "redirect_uri": {s.issuer + "/oauth2/callback/" + name}}
	req, _ := http.NewRequest("POST", p.tokenURL, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	var tok struct {
		AccessToken string `json:"access_token"`
	}
	if !doJSON(hc, req, &tok) || tok.AccessToken == "" {
		return identity{}, false
	}
	req, _ = http.NewRequest("GET", p.userURL, nil)
	req.Header.Set("Authorization", "Bearer "+tok.AccessToken)
	var u map[string]any
	if !doJSON(hc, req, &u) {
		return identity{}, false
	}
	str := func(keys ...string) string {
		for _, k := range keys {
			switch v := u[k].(type) {
			case string:
				if v != "" {
					return v
				}
			case float64:
				b, _ := json.Marshal(int64(v))
				return string(b)
			}
		}
		return ""
	}
	id := identity{name, str("id"), str("real_name", "name", "login"), str("default_email", "email")}
	return id, id.ID != ""
}

func doJSON(c *http.Client, req *http.Request, v any) bool {
	resp, err := c.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	return resp.StatusCode == 200 && json.NewDecoder(resp.Body).Decode(v) == nil
}

func (s *server) providerCallback(w http.ResponseWriter, r *http.Request) {
	name, q := r.PathValue("provider"), r.URL.Query()
	var st loginState
	cookie, err := r.Cookie("as_browser")
	if !kit.Take(s.db, "oauth2_login:"+q.Get("state"), &st) || err != nil ||
		st.Browser != kit.Hash(cookie.Value) || st.Provider != name {
		show(w, 400, pageData{Title: "Ошибка", Text: "Сессия входа истекла или не найдена"})
		return
	}
	idu, ok := s.fetchIdentity(name, q.Get("code"))
	if !ok {
		if st.Kind == "code" {
			redirectWith(w, r, st.RedirectURI, map[string]string{"error": "access_denied", "state": st.State})
		} else {
			show(w, 400, pageData{Title: "Ошибка", Text: "Вход не выполнен"})
		}
		return
	}
	if st.Kind == "device" {
		s.askDevice(w, st.UserCode, idu)
		return
	}
	if cl, ok := s.client(st.ClientID); !ok {
		show(w, 400, pageData{Title: "Ошибка", Text: "Клиент недоступен"})
		return
	} else if cl.Consent {
		s.askConsent(w, cl, st, idu)
		return
	}
	s.grantCode(w, r, st, idu)
}

func (s *server) askConsent(w http.ResponseWriter, cl oauthClient, st loginState, idu identity) {
	ticket := kit.Random(32)
	if kit.Save(s.db, "consent:"+ticket, codeData{st, idu}, 5*time.Minute) != nil {
		show(w, 503, pageData{Title: "Ошибка", Text: "Попробуйте позже"})
		return
	}
	u, _ := url.Parse(st.RedirectURI)
	show(w, 200, pageData{Title: "Разрешить доступ?", Confirm: ticket, Action: "/oauth2/consent",
		Text: "Приложение «" + cl.Name + "» (ответ уйдёт на " + u.Host + ") получит доступ к вашим проектам. Если вы не подключали его сами, закройте страницу."})
}

func (s *server) consent(w http.ResponseWriter, r *http.Request) {
	var d codeData
	ticket := r.PostFormValue("ticket")
	// cookie браузера, начавшего вход: билет нельзя использовать из другого браузера
	cookie, err := r.Cookie("as_browser")
	if !kit.Take(s.db, "consent:"+ticket, &d) || err != nil || d.Browser != kit.Hash(cookie.Value) {
		show(w, 400, pageData{Title: "Ошибка", Text: "Подтверждение устарело"})
		return
	}
	s.grantCode(w, r, d.loginState, d.IdpUser)
}

func (s *server) grantCode(w http.ResponseWriter, r *http.Request, st loginState, idu identity) {
	code := kit.Random(32)
	kit.Save(s.db, "oauth2_authorization_code:"+kit.Hash(st.ClientID+code), codeData{st, idu}, time.Minute)
	redirectWith(w, r, st.RedirectURI, map[string]string{"code": code, "state": st.State})
}

// --- Device flow ---

type deviceData struct {
	ClientID string
	Scope    []string
	UserCode string
	UserID   string // пусто, пока пользователь не подтвердил вход
}

func (s *server) deviceAuthorize(w http.ResponseWriter, r *http.Request) {
	cl, errCode := s.authClient(r)
	if errCode != "" {
		kit.Fail(w, 400, errCode)
		return
	}
	if !slices.Contains(cl.Grants, grantDevice) {
		kit.Fail(w, 400, "unauthorized_client")
		return
	}
	scope := strings.Fields(r.PostForm.Get("scope"))
	if len(scope) == 0 {
		scope = []string{"core:read:write"}
	}
	for _, sc := range scope {
		if !slices.Contains(cl.Scopes, sc) {
			kit.Fail(w, 400, "invalid_scope")
			return
		}
	}
	device := kit.Random(32)
	const abc = "BCDFGHJKLMNPQRSTVWXZ"
	var user strings.Builder
	for _, c := range []byte(kit.Random(16))[:8] {
		user.WriteByte(abc[int(c)%len(abc)])
	}
	code := user.String()[:4] + "-" + user.String()[4:]
	key := kit.Hash(cl.ID + device)
	kit.Save(s.db, "device:"+key, deviceData{ClientID: cl.ID, Scope: scope, UserCode: code}, 10*time.Minute)
	s.db.Set("user_code:"+code, key, 10*time.Minute)
	kit.JSON(w, 200, map[string]any{"device_code": device, "user_code": code,
		"verification_uri":          s.issuer + "/oauth2/device/confirm",
		"verification_uri_complete": s.issuer + "/oauth2/device/confirm?user_code=" + code,
		"expires_in":                600, "interval": 5})
}

func (s *server) devicePage(w http.ResponseWriter, r *http.Request) {
	code := strings.ToUpper(strings.TrimSpace(r.URL.Query().Get("user_code")))
	if _, err := s.db.Get("user_code:" + code); err != nil {
		show(w, 400, pageData{Title: "Код не найден", Text: "Запросите новый код в приложении"})
		return
	}
	s.chooseProvider(w, r, loginState{Kind: "device", UserCode: code}, "")
}

type deviceTicket struct {
	UserCode string
	User     identity
}

// askDevice требует явного согласия: присланная кем-то ссылка не должна
// давать доступ к аккаунту сразу после входа.
func (s *server) askDevice(w http.ResponseWriter, userCode string, idu identity) {
	ticket := kit.Random(32)
	if err := kit.Save(s.db, "device_ticket:"+ticket, deviceTicket{userCode, idu}, 5*time.Minute); err != nil {
		show(w, 503, pageData{Title: "Ошибка", Text: "Попробуйте позже"})
		return
	}
	show(w, 200, pageData{Title: "Разрешить вход?", Code: userCode, Confirm: ticket, Action: "/oauth2/device/approve",
		Text: "Другое устройство или бот получит доступ к вашим проектам. Подтверждайте, только если код запросили вы сами. Иначе закройте страницу."})
}

func (s *server) deviceApprove(w http.ResponseWriter, r *http.Request) {
	var t deviceTicket
	if !kit.Take(s.db, "device_ticket:"+r.PostFormValue("ticket"), &t) {
		show(w, 400, pageData{Title: "Ошибка", Text: "Подтверждение устарело"})
		return
	}
	s.approveDevice(w, t.UserCode, t.User)
}

func (s *server) approveDevice(w http.ResponseWriter, userCode string, idu identity) {
	key, err := s.db.GetDel("user_code:" + userCode)
	var d deviceData
	if err != nil || !kit.Load(s.db, "device:"+key, &d) {
		show(w, 400, pageData{Title: "Код истёк", Text: "Запросите новый код"})
		return
	}
	u, err := s.findOrCreate(idu)
	if err != nil || !u.Active {
		show(w, 403, pageData{Title: "Доступ запрещён", Text: "Учётная запись заблокирована"})
		return
	}
	d.UserID = u.ID
	kit.Save(s.db, "device:"+key, d, 5*time.Minute)
	show(w, 200, pageData{Title: "Готово", Text: "Вход подтверждён. Вернитесь в приложение."})
}
