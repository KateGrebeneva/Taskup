// Выдача токенов: /oauth2/token.
package main

import (
	"mime"
	"net/http"
	"slices"
	"strings"
	"time"

	"taskup/internal/kit"
)

const refreshTTL = 30 * 24 * time.Hour

type session struct {
	ClientID, UserID, Resource string
	Scope                      []string
	CreatedAt, ExpiresAt       int64
}

// authClient разбирает форму и аутентифицирует клиента.
func (s *server) authClient(r *http.Request) (oauthClient, string) {
	ct, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if ct != "application/x-www-form-urlencoded" || r.ParseForm() != nil {
		return oauthClient{}, "invalid_request"
	}
	for _, v := range r.PostForm {
		if len(v) != 1 {
			return oauthClient{}, "invalid_request"
		}
	}
	cl, ok := s.client(r.PostForm.Get("client_id"))
	if !ok {
		return cl, "invalid_client"
	}
	secret := r.PostForm.Get("client_secret")
	if cl.SecretHash == "" && r.PostForm.Has("client_secret") {
		return cl, "invalid_request"
	}
	if cl.SecretHash != "" && !equal(kit.Hash(secret), cl.SecretHash) {
		return cl, "invalid_client"
	}
	return cl, ""
}

func (s *server) access(clientID, userID, resource string, scope []string) (string, error) {
	now := time.Now().Unix()
	return kit.Sign(s.key, s.kid, kit.Claims{Iss: s.issuer, Sub: userID, Aud: resource,
		ClientID: clientID, Iat: now, Exp: now + 300, Jti: kit.Random(16), Scope: scope})
}

// issue создаёт пару токенов. В БД лежит только хэш refresh-токена.
func (s *server) issue(w http.ResponseWriter, clientID, userID, resource string, scope []string, created int64) {
	at, err := s.access(clientID, userID, resource, scope)
	rt := kit.Random(32)
	h := kit.Hash(clientID + rt)
	now := time.Now()
	if created == 0 {
		created = now.Unix()
	}
	if err == nil {
		err = kit.Save(s.db, "rt:"+h, session{clientID, userID, resource, scope, created,
			now.Add(refreshTTL).Unix()}, refreshTTL)
	}
	if err == nil {
		_, err = s.db.Do("SADD", "user_sessions:"+userID, h)
	}
	if err != nil {
		kit.Fail(w, 500, "server_error")
		return
	}
	kit.JSON(w, 200, map[string]any{"access_token": at, "token_type": "Bearer", "expires_in": 300,
		"refresh_token": rt, "scope": strings.Join(scope, " "), "user_id": userID})
}

func (s *server) token(w http.ResponseWriter, r *http.Request) {
	cl, errCode := s.authClient(r)
	if errCode != "" {
		kit.Fail(w, 400, errCode)
		return
	}
	f := r.PostForm
	grant := f.Get("grant_type")
	switch grant {
	case grantCode, grantRefresh, grantDevice, grantExchange:
	case "":
		kit.Fail(w, 400, "invalid_request")
		return
	default:
		kit.Fail(w, 400, "unsupported_grant_type")
		return
	}
	if !slices.Contains(cl.Grants, grant) {
		kit.Fail(w, 400, "unauthorized_client")
		return
	}
	switch grant {
	case grantCode:
		s.fromCode(w, cl, f.Get("code"), f.Get("redirect_uri"), f.Get("code_verifier"), f.Get("resource"))
	case grantRefresh:
		s.fromRefresh(w, cl, f.Get("refresh_token"), f.Get("resource"))
	case grantDevice:
		s.fromDevice(w, cl, f.Get("device_code"))
	case grantExchange:
		s.exchange(w, cl, f.Get("subject_token"), f.Get("subject_token_type"), f.Get("resource"), f.Get("scope"))
	}
}

func (s *server) fromCode(w http.ResponseWriter, cl oauthClient, code, uri, verifier, resource string) {
	if code == "" || uri == "" || verifier == "" || resource == "" {
		kit.Fail(w, 400, "invalid_request")
		return
	}
	var d codeData
	// Take: код одноразовый
	if !kit.Take(s.db, "oauth2_authorization_code:"+kit.Hash(cl.ID+code), &d) ||
		d.RedirectURI != uri || kit.Hash(verifier) != d.Challenge {
		kit.Fail(w, 400, "invalid_grant")
		return
	}
	if resource != d.Resource {
		kit.Fail(w, 400, "invalid_target")
		return
	}
	u, err := s.findOrCreate(d.IdpUser)
	if err != nil {
		kit.Fail(w, 500, "server_error")
		return
	}
	if !u.Active {
		kit.Fail(w, 403, "access_denied")
		return
	}
	s.issue(w, cl.ID, u.ID, d.Resource, d.Scope, 0)
}

func (s *server) fromRefresh(w http.ResponseWriter, cl oauthClient, rt, resource string) {
	if rt == "" || resource == "" {
		kit.Fail(w, 400, "invalid_request")
		return
	}
	h := kit.Hash(cl.ID + rt)
	var ses session
	if !kit.Load(s.db, "rt:"+h, &ses) || time.Now().Unix() >= ses.ExpiresAt {
		kit.Fail(w, 400, "invalid_grant")
		return
	}
	if resource != ses.Resource {
		kit.Fail(w, 400, "invalid_target")
		return
	}
	if u, ok := s.user(ses.UserID); !ok || !u.Active {
		kit.Fail(w, 403, "access_denied")
		return
	}
	// атомарное удаление: из двух одновременных запросов пройдёт только один
	if !kit.Take(s.db, "rt:"+h, &ses) {
		kit.Fail(w, 400, "invalid_grant")
		return
	}
	s.db.Do("SREM", "user_sessions:"+ses.UserID, h)
	s.issue(w, cl.ID, ses.UserID, ses.Resource, ses.Scope, ses.CreatedAt)
}

func (s *server) fromDevice(w http.ResponseWriter, cl oauthClient, device string) {
	if device == "" {
		kit.Fail(w, 400, "invalid_request")
		return
	}
	key := kit.Hash(cl.ID + device)
	var d deviceData
	if !kit.Load(s.db, "device:"+key, &d) {
		kit.Fail(w, 400, "expired_token")
		return
	}
	if d.UserID == "" {
		kit.Fail(w, 400, "authorization_pending")
		return
	}
	if !kit.Take(s.db, "device:"+key, &d) {
		kit.Fail(w, 400, "invalid_grant")
		return
	}
	s.issue(w, cl.ID, d.UserID, resCore, d.Scope, 0)
}

func (s *server) exchange(w http.ResponseWriter, cl oauthClient, subject, subjectType, resource, scopeStr string) {
	if subject == "" || resource == "" || subjectType != "urn:ietf:params:oauth:token-type:access_token" {
		kit.Fail(w, 400, "invalid_request")
		return
	}
	if resource != s.issuer && resource != resCore {
		kit.Fail(w, 400, "invalid_target")
		return
	}
	c, err := kit.Verify(subject, s.issuer, s.publicKey)
	if err != nil {
		kit.Fail(w, 400, "invalid_grant")
		return
	}
	// MCP-сервер меняет токен, выданный MCP-клиенту для ресурса /mcp
	mcp := cl.ID == "mcp-server" && c.Aud == s.issuer+"/mcp" && resource == resCore
	if !mcp && c.ClientID != cl.ID {
		kit.Fail(w, 400, "invalid_grant")
		return
	}
	if u, ok := s.user(c.Sub); !ok || !u.Active {
		kit.Fail(w, 400, "invalid_grant")
		return
	}
	scope := strings.Fields(scopeStr)
	if len(scope) == 0 {
		if mcp {
			scope = []string{"core:read:write"}
		} else {
			scope = c.Scope
		}
	}
	for _, sc := range scope {
		if !slices.Contains(cl.Scopes, sc) || (!mcp && !c.Has(sc)) {
			kit.Fail(w, 400, "invalid_scope")
			return
		}
	}
	at, err := s.access(cl.ID, c.Sub, resource, scope)
	if err != nil {
		kit.Fail(w, 500, "server_error")
		return
	}
	kit.JSON(w, 200, map[string]any{"access_token": at, "token_type": "Bearer", "expires_in": 300,
		"issued_token_type": "urn:ietf:params:oauth:token-type:access_token", "scope": strings.Join(scope, " ")})
}
