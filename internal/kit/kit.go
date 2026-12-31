// Package kit - общие функции всех Go-сервисов.
package kit

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log"
	"math/big"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"taskup/internal/redis"
)

var B64 = base64.RawURLEncoding

func Env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		if k == "AUTH_URL" || k == "CORE_URL" {
			return strings.TrimRight(v, "/") // Vercel может отдать адрес со слешем в конце
		}
		return v
	}
	return def
}

// Random возвращает n случайных байт в Base64URL.
func Random(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return B64.EncodeToString(b)
}

func Hash(s string) string {
	h := sha256.Sum256([]byte(s))
	return B64.EncodeToString(h[:])
}

func JSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func Fail(w http.ResponseWriter, code int, e string) { JSON(w, code, map[string]string{"error": e}) }

// Save / Load хранят структуры в Redis в виде JSON.
func Save(r *redis.Client, key string, v any, ttl time.Duration) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return r.Set(key, string(b), ttl)
}

func Load(r *redis.Client, key string, v any) bool {
	s, err := r.Get(key)
	return err == nil && json.Unmarshal([]byte(s), v) == nil
}

// Take читает и сразу удаляет запись (одноразовые коды и токены).
func Take(r *redis.Client, key string, v any) bool {
	s, err := r.GetDel(key)
	return err == nil && json.Unmarshal([]byte(s), v) == nil
}

func Serve(addr string, h http.Handler) {
	s := &http.Server{Addr: addr, Handler: h, ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout: 30 * time.Second, WriteTimeout: 30 * time.Second}
	log.Println("listening on", addr)
	log.Fatal(s.ListenAndServe())
}

// Claims - содержимое access-токена.
type Claims struct {
	Iss      string   `json:"iss"`
	Sub      string   `json:"sub"`
	Aud      string   `json:"aud"`
	ClientID string   `json:"client_id"`
	Iat      int64    `json:"iat"`
	Exp      int64    `json:"exp"`
	Jti      string   `json:"jti"`
	Scope    []string `json:"scope"`
}

func (c Claims) Has(scope string) bool {
	for _, s := range c.Scope {
		if s == scope {
			return true
		}
	}
	return false
}

func Sign(key *rsa.PrivateKey, kid string, c Claims) (string, error) {
	h, _ := json.Marshal(map[string]string{"alg": "RS256", "typ": "JWT", "kid": kid})
	p, _ := json.Marshal(c)
	msg := B64.EncodeToString(h) + "." + B64.EncodeToString(p)
	sum := sha256.Sum256([]byte(msg))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	if err != nil {
		return "", err
	}
	return msg + "." + B64.EncodeToString(sig), nil
}

var errToken = errors.New("invalid token")

// Verify проверяет подпись, срок, издателя. Audience проверяет вызывающий код.
func Verify(token, issuer string, keyByID func(string) *rsa.PublicKey) (Claims, error) {
	var c Claims
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return c, errToken
	}
	var head struct{ Alg, Kid string }
	hb, err1 := B64.DecodeString(parts[0])
	pb, err2 := B64.DecodeString(parts[1])
	sig, err3 := B64.DecodeString(parts[2])
	if err1 != nil || err2 != nil || err3 != nil || json.Unmarshal(hb, &head) != nil || head.Alg != "RS256" {
		return c, errToken
	}
	key := keyByID(head.Kid)
	if key == nil {
		return c, errToken
	}
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if rsa.VerifyPKCS1v15(key, crypto.SHA256, sum[:], sig) != nil {
		return c, errToken
	}
	if json.Unmarshal(pb, &c) != nil || c.Iss != issuer || time.Now().Unix() >= c.Exp {
		return c, errToken
	}
	return c, nil
}

// JWKS загружает и кэширует публичные ключи сервера авторизации.
type JWKS struct {
	URL  string
	mu   sync.Mutex
	keys map[string]*rsa.PublicKey
	last time.Time
}

func (j *JWKS) Key(kid string) *rsa.PublicKey {
	j.mu.Lock()
	defer j.mu.Unlock()
	if k := j.keys[kid]; k != nil || time.Since(j.last) < 5*time.Second {
		return k
	}
	j.last = time.Now()
	resp, err := (&http.Client{Timeout: 5 * time.Second}).Get(j.URL)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	var doc struct {
		Keys []struct{ Kid, N, E string }
	}
	if json.NewDecoder(resp.Body).Decode(&doc) != nil {
		return nil
	}
	j.keys = map[string]*rsa.PublicKey{}
	for _, k := range doc.Keys {
		n, err1 := B64.DecodeString(k.N)
		e, err2 := B64.DecodeString(k.E)
		if err1 == nil && err2 == nil {
			j.keys[k.Kid] = &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: int(new(big.Int).SetBytes(e).Int64())}
		}
	}
	return j.keys[kid]
}

func Bearer(r *http.Request) string {
	t, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok {
		return ""
	}
	return t
}
