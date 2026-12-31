// Пользователи и их администрирование.
package main

import (
	"crypto/rsa"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"taskup/internal/kit"
)

type user struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	Email     string   `json:"email"`
	Provider  string   `json:"provider"`
	Roles     []string `json:"roles"`
	Active    bool     `json:"active"`
	CreatedAt int64    `json:"created_at"`
}

func (s *server) publicKey(kid string) *rsa.PublicKey {
	if kid == s.kid {
		return &s.key.PublicKey
	}
	return nil
}

func (s *server) user(id string) (user, bool) {
	var u user
	return u, kit.Load(s.db, "user:"+id, &u)
}

func (s *server) findOrCreate(i identity) (user, error) {
	link := "idp:" + i.Provider + ":" + i.ID
	// запись пользователя создаётся раньше ссылки, чтобы ссылка никогда не вела в пустоту
	if id, err := s.db.Get(link); err == nil {
		if u, ok := s.user(id); ok {
			return u, nil
		}
	}
	u := user{ID: kit.Random(12), Name: i.Name, Email: i.Email, Provider: i.Provider,
		Roles: []string{"user"}, Active: true, CreatedAt: time.Now().Unix()}
	admins := "," + kit.Env("ADMIN_EMAILS", "") + ","
	if i.Email != "" && strings.Contains(admins, ","+i.Email+",") {
		u.Roles = append(u.Roles, "admin")
	}
	if err := kit.Save(s.db, "user:"+u.ID, u, 0); err != nil {
		return u, err
	}
	s.db.Do("SET", link, u.ID, "NX")
	id, err := s.db.Get(link)
	if err != nil {
		return u, err
	}
	if id != u.ID { // другая реплика успела раньше
		s.db.Del("user:" + u.ID)
		if old, ok := s.user(id); ok {
			return old, nil
		}
		return u, errors.New("user lost")
	}
	_, err = s.db.Do("SADD", "users", u.ID)
	return u, err
}

// caller проверяет токен доступа к самому серверу авторизации (aud = issuer).
func (s *server) caller(w http.ResponseWriter, r *http.Request) (user, kit.Claims, bool) {
	c, err := kit.Verify(kit.Bearer(r), s.issuer, s.publicKey)
	if err != nil || c.Aud != s.issuer {
		w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
		kit.Fail(w, 401, "invalid_token")
		return user{}, c, false
	}
	u, ok := s.user(c.Sub)
	if !ok || !u.Active {
		kit.Fail(w, 403, "access_denied")
		return u, c, false
	}
	return u, c, true
}

func (s *server) me(w http.ResponseWriter, r *http.Request) {
	if u, _, ok := s.caller(w, r); ok {
		kit.JSON(w, 200, u)
	}
}

func (s *server) userByID(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := s.caller(w, r); !ok {
		return
	}
	u, ok := s.user(r.PathValue("id"))
	if !ok {
		kit.Fail(w, 404, "not_found")
		return
	}
	kit.JSON(w, 200, map[string]string{"id": u.ID, "name": u.Name})
}

func (s *server) logoutAll(w http.ResponseWriter, r *http.Request) {
	u, _, ok := s.caller(w, r)
	if !ok {
		return
	}
	hashes, err := s.db.Members("user_sessions:" + u.ID)
	if err != nil {
		kit.Fail(w, 500, "server_error")
		return
	}
	n := 0
	for _, h := range hashes {
		if v, err := s.db.Do("DEL", "rt:"+h); err == nil && v == int64(1) {
			n++
		}
		s.db.Do("SREM", "user_sessions:"+u.ID, h)
	}
	kit.JSON(w, 200, map[string]int{"deleted_sessions": n})
}

func (s *server) admin(w http.ResponseWriter, r *http.Request) bool {
	u, c, ok := s.caller(w, r)
	if !ok {
		return false
	}
	for _, role := range u.Roles {
		if role == "admin" && c.Has("admin:read:write") {
			return true
		}
	}
	kit.Fail(w, 403, "access_denied")
	return false
}

func (s *server) adminList(w http.ResponseWriter, r *http.Request) {
	if !s.admin(w, r) {
		return
	}
	ids, _ := s.db.Members("users")
	out := []user{}
	for _, id := range ids {
		if u, ok := s.user(id); ok {
			out = append(out, u)
		}
	}
	kit.JSON(w, 200, out)
}

func (s *server) adminUser(w http.ResponseWriter, r *http.Request) {
	if !s.admin(w, r) {
		return
	}
	u, ok := s.user(r.PathValue("id"))
	if !ok {
		kit.Fail(w, 404, "not_found")
		return
	}
	kit.JSON(w, 200, u)
}

func (s *server) adminPatch(w http.ResponseWriter, r *http.Request) {
	if !s.admin(w, r) {
		return
	}
	u, ok := s.user(r.PathValue("id"))
	if !ok {
		kit.Fail(w, 404, "not_found")
		return
	}
	var in struct{ Active *bool }
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&in) != nil || in.Active == nil {
		kit.Fail(w, 400, "invalid_request")
		return
	}
	u.Active = *in.Active
	kit.Save(s.db, "user:"+u.ID, u, 0)
	kit.JSON(w, 200, u)
}
