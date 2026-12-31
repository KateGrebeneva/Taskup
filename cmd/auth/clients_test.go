package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCIMD(t *testing.T) {
	var base, redirect string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"client_id":"%s%s","client_name":"Агент","redirect_uris":["%s"]}`, base, r.URL.Path, redirect)
	}))
	defer srv.Close()
	base, redirect = srv.URL, "http://127.0.0.1:1000/cb"

	// настоящий клиент не пускает во внутреннюю сеть
	if _, ok := (&server{}).client(base + "/c.json"); ok {
		t.Fatal("SSRF: загружен документ с loopback-адреса")
	}
	old := cimdHTTP
	cimdHTTP = srv.Client()
	defer func() { cimdHTTP = old }()
	c, ok := (&server{}).client(base + "/c.json")
	if !ok || !c.Consent || len(c.Scopes) != 1 || c.Scopes[0] != "mcp:read:write" {
		t.Fatalf("документ не принят: %+v", c)
	}
	if !redirectAllowed(c.Redirects, "http://127.0.0.1:5555/cb") || redirectAllowed(c.Redirects, "http://127.0.0.1:5555/other") {
		t.Fatal("неверная проверка redirect_uri")
	}
	for _, bad := range []string{base, base + "/c.json?x=1", base + "/c.json#f"} {
		if _, ok := (&server{}).client(bad); ok {
			t.Fatal("принят недопустимый client_id", bad)
		}
	}
	redirect = "http://evil.example/cb"
	if _, ok := (&server{}).client(base + "/c.json"); ok {
		t.Fatal("принят http redirect на внешний хост")
	}
}
