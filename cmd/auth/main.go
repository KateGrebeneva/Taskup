// Сервер авторизации: OAuth 2.1 (code+PKCE, refresh, device, token-exchange).
package main

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/subtle"
	"crypto/x509"
	"log"
	"math/big"
	"net/http"
	"strings"

	"taskup/internal/kit"
	"taskup/internal/redis"
)

const (
	grantCode     = "authorization_code"
	grantRefresh  = "refresh_token"
	grantDevice   = "urn:ietf:params:oauth:grant-type:device_code"
	grantExchange = "urn:ietf:params:oauth:grant-type:token-exchange"
	resCore       = "urn:core:internal"
)

type oauthClient struct {
	ID, Name, SecretHash string
	Redirects            []string
	Grants               []string
	Scopes               []string
	Consent              bool // сторонний клиент: спрашиваем пользователя
}

type server struct {
	db      *redis.Client
	issuer  string
	key     *rsa.PrivateKey
	kid     string
	clients map[string]oauthClient
	devMode bool
}

// loadKey: все реплики должны подписывать одним ключом, поэтому он общий в БД.
func loadKey(db *redis.Client) (*rsa.PrivateKey, string) {
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		log.Fatal(err)
	}
	// NX: если другая реплика успела первой, берём её ключ
	db.Do("SET", "as:signing_key", kit.B64.EncodeToString(x509.MarshalPKCS1PrivateKey(k)), "NX")
	s, err := db.Get("as:signing_key")
	if err != nil {
		log.Fatal("redis: ", err)
	}
	der, _ := kit.B64.DecodeString(s)
	k, err = x509.ParsePKCS1PrivateKey(der)
	if err != nil {
		log.Fatal(err)
	}
	return k, kit.Hash(k.N.String())[:12]
}

func main() {
	app := strings.TrimRight(kit.Env("APP_URL", "http://localhost:8080"), "/")
	s := &server{db: redis.New(kit.Env("REDIS_ADDR", "localhost:6379")), issuer: app,
		devMode: kit.Env("DEV_LOGIN", "0") == "1"}
	s.key, s.kid = loadKey(s.db)
	userScopes := []string{"core:read:write", "admin:read:write"}
	s.clients = map[string]oauthClient{}
	builtin := func(id, secret string, c oauthClient) {
		c.ID = id
		if secret != "" {
			c.SecretHash = kit.Hash(kit.Env(secret, ""))
			if kit.Env(secret, "") == "" {
				log.Fatalf("не задан %s", secret)
			}
		}
		s.clients[id] = c
	}
	builtin("web", "WEB_SECRET", oauthClient{Redirects: []string{app + "/login/callback"},
		Grants: []string{grantCode, grantRefresh, grantDevice, grantExchange}, Scopes: userScopes})
	builtin("telegram", "TG_SECRET", oauthClient{Grants: []string{grantDevice, grantRefresh, grantExchange}, Scopes: userScopes})
	builtin("mcp-server", "MCP_SECRET", oauthClient{Grants: []string{grantExchange}, Scopes: []string{"core:read:write"}})
	builtin("mcp-client", "", oauthClient{Name: "MCP-клиент", Consent: true, Grants: []string{grantCode, grantRefresh},
		Redirects: []string{"http://127.0.0.1:33418/callback", "http://localhost:33418/callback"},
		Scopes:    []string{"mcp:read:write"}})

	m := http.NewServeMux()
	m.HandleFunc("GET /.well-known/oauth-authorization-server", s.metadata)
	m.HandleFunc("GET /oauth2/jwks", s.jwks)
	m.HandleFunc("GET /oauth2/authorize", s.authorize)
	m.HandleFunc("GET /oauth2/login/{provider}", s.providerLogin)
	m.HandleFunc("GET /oauth2/callback/{provider}", s.providerCallback)
	m.HandleFunc("POST /oauth2/device/authorize", s.deviceAuthorize)
	m.HandleFunc("GET /oauth2/device/confirm", s.devicePage)
	m.HandleFunc("POST /oauth2/device/approve", s.deviceApprove)
	m.HandleFunc("POST /oauth2/consent", s.consent)
	m.HandleFunc("POST /oauth2/token", s.token)
	m.HandleFunc("GET /users/me", s.me)
	m.HandleFunc("GET /users/{id}", s.userByID)
	m.HandleFunc("POST /users/me/logout", s.logoutAll)
	m.HandleFunc("GET /admin/users", s.adminList)
	m.HandleFunc("GET /admin/users/{id}", s.adminUser)
	m.HandleFunc("POST /admin/clients", s.createClient)
	m.HandleFunc("GET /admin/clients", s.listClients)
	m.HandleFunc("GET /admin/clients/{id}", s.getClient)
	m.HandleFunc("PATCH /admin/clients/{id}", s.patchClient)
	m.HandleFunc("POST /admin/clients/{id}/client-secret", s.newSecret)
	m.HandleFunc("PATCH /admin/users/{id}", s.adminPatch)
	kit.Serve(kit.Env("LISTEN", ":8081"), m)
}

func (s *server) metadata(w http.ResponseWriter, _ *http.Request) {
	kit.JSON(w, 200, map[string]any{
		"issuer":                                s.issuer,
		"authorization_endpoint":                s.issuer + "/oauth2/authorize",
		"device_authorization_endpoint":         s.issuer + "/oauth2/device/authorize",
		"token_endpoint":                        s.issuer + "/oauth2/token",
		"jwks_uri":                              s.issuer + "/oauth2/jwks",
		"response_types_supported":              []string{"code"},
		"response_modes_supported":              []string{"query"},
		"grant_types_supported":                 []string{grantCode, grantRefresh, grantDevice, grantExchange},
		"token_endpoint_auth_methods_supported": []string{"none", "client_secret_post"},
		"client_id_metadata_document_supported": true,
		"code_challenge_methods_supported":      []string{"S256"},
		"scopes_supported":                      []string{"mcp:read:write", "core:read:write", "admin:read:write"},
	})
}

func (s *server) jwks(w http.ResponseWriter, _ *http.Request) {
	kit.JSON(w, 200, map[string]any{"keys": []map[string]string{{
		"kty": "RSA", "use": "sig", "alg": "RS256", "kid": s.kid,
		"n": kit.B64.EncodeToString(s.key.N.Bytes()),
		"e": kit.B64.EncodeToString(big.NewInt(int64(s.key.E)).Bytes()),
	}}})
}

func equal(a, b string) bool { return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1 }
