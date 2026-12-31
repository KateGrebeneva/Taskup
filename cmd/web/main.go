// Web-бэкенд: сессии браузера, вход через OAuth и прокси к API (BFF).
// Токены хранятся только здесь, браузер получает лишь cookie session_id.
package main

import (
	"bytes"
	"embed"
	"encoding/json"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"taskup/internal/kit"
	"taskup/internal/redis"
)

//go:embed static
var static embed.FS

const resCore = "urn:core:internal"

type session struct {
	UserID       string `json:"user_id"`
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	ASToken      string `json:"access_token_as"`
	ASExpires    int64  `json:"as_expires_at"`
	ExpiresAt    int64  `json:"expires_at"`
}

type preAuth struct{ State, Verifier, DeviceCode, Next string }

type tokens struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	ExpiresIn    int64  `json:"expires_in"`
	UserID       string `json:"user_id"`
	Error        string `json:"error"`
}

type web struct {
	db                                   *redis.Client
	app, authURL, coreURL, secret        string
	yandexKey, yandexFolder, yandexModel string
	hc                                   *http.Client
}

func (s *web) cookie(w http.ResponseWriter, name, value, path string, age int) {
	http.SetCookie(w, &http.Cookie{Name: name, Value: value, Path: path, MaxAge: age, HttpOnly: true,
		Secure: strings.HasPrefix(s.app, "https"), SameSite: http.SameSiteLaxMode})
}

func (s *web) post(path string, form url.Values) (tokens, bool) {
	var t tokens
	form.Set("client_id", "web")
	form.Set("client_secret", s.secret)
	resp, err := s.hc.PostForm(s.authURL+path, form)
	if err != nil {
		return t, false
	}
	defer resp.Body.Close()
	err = json.NewDecoder(resp.Body).Decode(&t)
	return t, err == nil && resp.StatusCode == 200
}

// current возвращает сессию с действующим токеном, при необходимости обновляя его.
func (s *web) current(w http.ResponseWriter, r *http.Request) (string, *session) {
	c, err := r.Cookie("session_id")
	if err != nil {
		return "", nil
	}
	key := "session:" + c.Value
	var ses session
	drop := func() (string, *session) {
		s.cookie(w, "session_id", "", "/", -1)
		return "", nil
	}
	for i := 0; i < 50; i++ {
		if !kit.Load(s.db, key, &ses) {
			return drop()
		}
		if time.Now().Unix() < ses.ExpiresAt-20 {
			return key, &ses
		}
		// блокировка: refresh-токен одноразовый, обновлять должен один запрос
		lock, _ := s.db.Do("SET", "lock:"+key, "1", "NX", "PX", "10000")
		if lock != "OK" {
			time.Sleep(100 * time.Millisecond)
			continue
		}
		defer s.db.Del("lock:" + key)
		if !kit.Load(s.db, key, &ses) {
			return drop()
		}
		if time.Now().Unix() < ses.ExpiresAt-20 {
			return key, &ses
		}
		t, ok := s.post("/oauth2/token", url.Values{"grant_type": {"refresh_token"},
			"refresh_token": {ses.RefreshToken}, "resource": {resCore}})
		if !ok {
			if t.Error == "invalid_grant" {
				s.db.Del(key)
				return drop()
			}
			return "", nil
		}
		ses.AccessToken, ses.RefreshToken = t.AccessToken, t.RefreshToken
		ses.ExpiresAt = time.Now().Unix() + t.ExpiresIn
		kit.Save(s.db, key, ses, 30*24*time.Hour)
		return key, &ses
	}
	return "", nil
}

// asToken меняет токен ядра на токен сервера авторизации (token exchange).
func (s *web) asToken(key string, ses *session) (string, bool) {
	if ses.ASToken != "" && time.Now().Unix() < ses.ASExpires-20 {
		return ses.ASToken, true
	}
	t, ok := s.post("/oauth2/token", url.Values{
		"grant_type":         {"urn:ietf:params:oauth:grant-type:token-exchange"},
		"subject_token":      {ses.AccessToken},
		"subject_token_type": {"urn:ietf:params:oauth:token-type:access_token"},
		"resource":           {s.app}})
	if !ok {
		return "", false
	}
	ses.ASToken, ses.ASExpires = t.AccessToken, time.Now().Unix()+t.ExpiresIn
	kit.Save(s.db, key, ses, 30*24*time.Hour)
	return t.AccessToken, true
}

func (s *web) page(w http.ResponseWriter, name string) {
	b, err := static.ReadFile("static/" + name)
	if err != nil {
		http.NotFound(w, nil)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Write(b)
}

func (s *web) home(w http.ResponseWriter, r *http.Request) {
	if _, ses := s.current(w, r); ses == nil {
		s.page(w, "landing.html") // гостям - лендинг
		return
	}
	s.page(w, "app.html")
}

func (s *web) loginPage(w http.ResponseWriter, r *http.Request) {
	if _, ses := s.current(w, r); ses != nil {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	s.page(w, "login.html")
}

// start начинает вход по коду авторизации с PKCE.
func (s *web) start(w http.ResponseWriter, r *http.Request) {
	hint := r.URL.Query().Get("provider")
	id := kit.Random(32)
	p := preAuth{State: kit.Random(32), Verifier: kit.Random(32)}
	// Куда вернуться после входа: разрешён только мини-апп, чтобы не было открытого редиректа.
	if r.URL.Query().Get("next") == "/miniapp" {
		p.Next = "/miniapp"
	}
	if err := kit.Save(s.db, "auth_session:"+id, p, 10*time.Minute); err != nil {
		http.Error(w, "Хранилище недоступно", 503)
		return
	}
	s.cookie(w, "auth_session_id", id, "/login", 600)
	q := url.Values{"response_type": {"code"}, "client_id": {"web"}, "redirect_uri": {s.app + "/login/callback"},
		"code_challenge": {kit.Hash(p.Verifier)}, "code_challenge_method": {"S256"}, "resource": {resCore},
		"scope": {"core:read:write admin:read:write"}, "state": {p.State}}
	if hint == "yandex" || hint == "github" {
		q.Set("idp_hint", hint)
	} else {
		q.Set("idp_hint", "choose")
	}
	http.Redirect(w, r, s.app+"/oauth2/authorize?"+q.Encode(), http.StatusFound)
}

func (s *web) open(w http.ResponseWriter, t tokens) bool {
	id := kit.Random(32)
	ses := session{UserID: t.UserID, AccessToken: t.AccessToken, RefreshToken: t.RefreshToken,
		ExpiresAt: time.Now().Unix() + t.ExpiresIn}
	if kit.Save(s.db, "session:"+id, ses, 30*24*time.Hour) != nil {
		return false
	}
	s.cookie(w, "session_id", id, "/", 30*24*3600)
	return true
}

func (s *web) callback(w http.ResponseWriter, r *http.Request) {
	fail := func(msg string) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(400)
		io.WriteString(w, "<p>"+msg+`</p><a href="/login">Вернуться к входу</a>`)
	}
	c, err := r.Cookie("auth_session_id")
	var p preAuth
	if err != nil || !kit.Take(s.db, "auth_session:"+c.Value, &p) {
		fail("Сессия входа истекла или не найдена.")
		return
	}
	s.cookie(w, "auth_session_id", "", "/login", -1)
	q := r.URL.Query()
	if len(q["state"]) != 1 || q.Get("state") != p.State || q.Get("error") != "" || q.Get("code") == "" {
		fail("Не удалось выполнить вход.")
		return
	}
	t, ok := s.post("/oauth2/token", url.Values{"grant_type": {"authorization_code"}, "code": {q.Get("code")},
		"redirect_uri": {s.app + "/login/callback"}, "code_verifier": {p.Verifier}, "resource": {resCore}})
	if !ok || !s.open(w, t) {
		fail("Не удалось выполнить вход.")
		return
	}
	if p.Next == "" {
		p.Next = "/"
	}
	http.Redirect(w, r, p.Next, http.StatusFound)
}

// deviceStart / devicePoll - "вход по коду": подтверждение с другого устройства.
func (s *web) deviceStart(w http.ResponseWriter, _ *http.Request) {
	resp, err := s.hc.PostForm(s.authURL+"/oauth2/device/authorize", url.Values{
		"client_id": {"web"}, "client_secret": {s.secret}, "scope": {"core:read:write admin:read:write"}})
	if err != nil {
		kit.Fail(w, 503, "temporarily_unavailable")
		return
	}
	defer resp.Body.Close()
	var d struct {
		DeviceCode string `json:"device_code"`
		UserCode   string `json:"user_code"`
		URI        string `json:"verification_uri_complete"`
	}
	if resp.StatusCode != 200 || json.NewDecoder(resp.Body).Decode(&d) != nil {
		kit.Fail(w, 502, "server_error")
		return
	}
	id := kit.Random(32)
	kit.Save(s.db, "auth_session:"+id, preAuth{DeviceCode: d.DeviceCode}, 10*time.Minute)
	s.cookie(w, "auth_session_id", id, "/login", 600)
	kit.JSON(w, 200, map[string]string{"user_code": d.UserCode, "url": d.URI})
}

func (s *web) devicePoll(w http.ResponseWriter, r *http.Request) {
	c, err := r.Cookie("auth_session_id")
	var p preAuth
	if err != nil || !kit.Load(s.db, "auth_session:"+c.Value, &p) || p.DeviceCode == "" {
		kit.JSON(w, 200, map[string]string{"status": "expired"})
		return
	}
	t, ok := s.post("/oauth2/token", url.Values{"grant_type": {"urn:ietf:params:oauth:grant-type:device_code"},
		"device_code": {p.DeviceCode}})
	switch {
	case ok && s.open(w, t):
		s.db.Del("auth_session:" + c.Value)
		s.cookie(w, "auth_session_id", "", "/login", -1)
		kit.JSON(w, 200, map[string]string{"status": "ok"})
	case t.Error == "authorization_pending":
		kit.JSON(w, 200, map[string]string{"status": "pending"})
	default:
		kit.JSON(w, 200, map[string]string{"status": "expired"})
	}
}

func (s *web) logout(w http.ResponseWriter, r *http.Request) {
	if r.PathValue("all") == "all" {
		if key, ses := s.current(w, r); ses != nil {
			if at, ok := s.asToken(key, ses); ok {
				req, _ := http.NewRequest("POST", s.authURL+"/users/me/logout", nil)
				req.Header.Set("Authorization", "Bearer "+at)
				if resp, err := s.hc.Do(req); err == nil {
					resp.Body.Close()
				}
			}
		}
	}
	if c, err := r.Cookie("session_id"); err == nil {
		s.db.Del("session:" + c.Value)
	}
	s.cookie(w, "session_id", "", "/", -1)
	http.Redirect(w, r, "/login", http.StatusFound)
}

// api пересылает /api/v1/... в ядро или сервер авторизации с нужным токеном.
func (s *web) api(w http.ResponseWriter, r *http.Request) {
	key, ses := s.current(w, r)
	if ses == nil {
		kit.Fail(w, 401, "unauthorized")
		return
	}
	// защита от CSRF: чужая страница не сможет добавить свой заголовок
	if r.Method != "GET" && r.Header.Get("X-Requested-With") != "kanban" {
		kit.Fail(w, 403, "forbidden")
		return
	}
	path := strings.TrimPrefix(r.URL.EscapedPath(), "/api/v1")
	if strings.Contains(strings.ToLower(path), "%2e") || strings.Contains(strings.ToLower(path), "%2f") {
		kit.Fail(w, 400, "invalid_request")
		return
	}
	base, token := s.coreURL, ses.AccessToken
	if strings.HasPrefix(path, "/users/") || path == "/admin/users" || strings.HasPrefix(path, "/admin/") {
		var ok bool
		if token, ok = s.asToken(key, ses); !ok {
			kit.Fail(w, 401, "session_expired")
			return
		}
		base = s.authURL
	}
	req, err := http.NewRequestWithContext(r.Context(), r.Method, base+path, http.MaxBytesReader(w, r.Body, 3<<20))
	if err != nil {
		kit.Fail(w, 400, "invalid_request")
		return
	}
	req.URL.RawQuery = r.URL.RawQuery
	req.ContentLength = r.ContentLength
	req.Header.Set("Content-Type", r.Header.Get("Content-Type"))
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := s.hc.Do(req)
	if err != nil {
		kit.Fail(w, 502, "bad_gateway")
		return
	}
	defer resp.Body.Close()
	for _, h := range []string{"Content-Type", "Content-Disposition", "Cache-Control", "X-Content-Type-Options"} {
		if v := resp.Header.Get(h); v != "" {
			w.Header().Set(h, v)
		}
	}
	w.WriteHeader(resp.StatusCode)
	io.Copy(w, resp.Body)
}

func (s *web) staticPage(w http.ResponseWriter, name, contentType string) {
	b, err := static.ReadFile("static/" + name)
	if err != nil {
		http.NotFound(w, nil)
		return
	}
	w.Header().Set("Content-Type", contentType)
	w.Write(b)
}

// assistant использует Yandex AI Studio через сервер: ключ никогда не отправляется в браузер.
func (s *web) assistant(w http.ResponseWriter, r *http.Request) {
	key, ses := s.current(w, r)
	_ = key
	if ses == nil {
		kit.Fail(w, 401, "unauthorized")
		return
	}
	if r.Method != http.MethodPost || r.Header.Get("X-Requested-With") != "kanban" {
		kit.Fail(w, 403, "forbidden")
		return
	}
	if s.yandexKey == "" || s.yandexFolder == "" {
		kit.Fail(w, 503, "assistant_not_configured")
		return
	}
	var in struct {
		Message string `json:"message"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&in) != nil || strings.TrimSpace(in.Message) == "" || len(in.Message) > 4000 {
		kit.Fail(w, 400, "invalid_request")
		return
	}
	model := s.yandexModel
	if model == "" {
		model = "yandexgpt/latest"
	}
	payload := map[string]any{"model": "gpt://" + s.yandexFolder + "/" + model, "messages": []any{map[string]string{"role": "system", "content": "Ты — встроенный помощник Taskup. Помогай планировать проекты, формулировать задачи, объяснять работу сервиса. Отвечай по-русски, кратко и структурированно. Не утверждай, что изменил задачи: ты только консультируешь."}, map[string]string{"role": "user", "content": in.Message}}, "temperature": 0.3, "max_tokens": 1200}
	body, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(r.Context(), "POST", "https://ai.api.cloud.yandex.net/v1/chat/completions", bytes.NewReader(body))
	if err != nil {
		kit.Fail(w, 502, "ai_unavailable")
		return
	}
	req.Header.Set("Authorization", "Api-Key "+s.yandexKey)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("OpenAI-Project", s.yandexFolder)
	resp, err := s.hc.Do(req)
	if err != nil {
		kit.Fail(w, 502, "ai_unavailable")
		return
	}
	defer resp.Body.Close()
	var out struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 || json.NewDecoder(resp.Body).Decode(&out) != nil || len(out.Choices) == 0 {
		kit.Fail(w, 502, "ai_request_failed")
		return
	}
	kit.JSON(w, 200, map[string]string{"answer": out.Choices[0].Message.Content})
}

func main() {
	s := &web{db: redis.New(kit.Env("REDIS_ADDR", "localhost:6379")),
		app:       strings.TrimRight(kit.Env("APP_URL", "http://localhost:8080"), "/"),
		authURL:   kit.Env("AUTH_URL", "http://localhost:8081"),
		coreURL:   kit.Env("CORE_URL", "http://localhost:8082"),
		secret:    kit.Env("WEB_SECRET", ""),
		yandexKey: kit.Env("YANDEX_AI_API_KEY", ""), yandexFolder: kit.Env("YANDEX_FOLDER_ID", ""), yandexModel: kit.Env("YANDEX_MODEL", "yandexgpt/latest"),
		hc: &http.Client{Timeout: 15 * time.Second}}
	files, _ := fs.Sub(static, "static")
	m := http.NewServeMux()
	m.Handle("GET /static/", http.StripPrefix("/static/", http.FileServerFS(files)))
	m.HandleFunc("GET /{$}", s.home)
	m.HandleFunc("GET /docs", func(w http.ResponseWriter, r *http.Request) { s.staticPage(w, "docs.html", "text/html; charset=utf-8") })
	m.HandleFunc("GET /openapi.yaml", func(w http.ResponseWriter, r *http.Request) {
		b, _ := static.ReadFile("../openapi.yaml")
		if len(b) == 0 {
			b, _ = static.ReadFile("static/openapi.yaml")
		}
		w.Header().Set("Content-Type", "application/yaml; charset=utf-8")
		w.Write(b)
	})
	m.HandleFunc("GET /miniapp", func(w http.ResponseWriter, r *http.Request) {
		if _, ses := s.current(w, r); ses == nil {
			http.Redirect(w, r, "/login?next=/miniapp", http.StatusFound)
			return
		}
		s.staticPage(w, "miniapp.html", "text/html; charset=utf-8")
	})
	m.HandleFunc("POST /assistant/chat", s.assistant)
	// публичные настройки для фронтенда; секретов здесь нет
	bot := strings.TrimPrefix(kit.Env("TG_BOT_USERNAME", ""), "@")
	if !regexp.MustCompile(`^[A-Za-z0-9_]{5,32}$`).MatchString(bot) {
		bot = ""
	}
	m.HandleFunc("GET /config", func(w http.ResponseWriter, _ *http.Request) {
		kit.JSON(w, 200, map[string]string{"bot": bot})
	})
	m.HandleFunc("GET /login", s.loginPage)
	m.HandleFunc("GET /login/start", s.start)
	m.HandleFunc("GET /login/callback", s.callback)
	m.HandleFunc("POST /login/code", s.deviceStart)
	m.HandleFunc("POST /login/code/poll", s.devicePoll)
	m.HandleFunc("POST /logout", s.logout)
	m.HandleFunc("POST /logout/{all}", s.logout)
	m.HandleFunc("/api/v1/", s.api)
	kit.Serve(kit.Env("LISTEN", ":8083"), m)
}
