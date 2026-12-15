package oidc

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDiscoveryURL(t *testing.T) {
	got := DiscoveryURL("https://idp.example.com/realms/app/")
	want := "https://idp.example.com/realms/app/.well-known/openid-configuration"
	if got != want {
		t.Fatalf("got %q want %q", got, want)
	}
	already := "https://idp.example.com/.well-known/openid-configuration"
	if DiscoveryURL(already) != already {
		t.Fatalf("should keep existing well-known URL")
	}
}

func TestValidateIssuerURL(t *testing.T) {
	if err := ValidateIssuerURL("https://login.example.com"); err != nil {
		t.Fatal(err)
	}
	if err := ValidateIssuerURL("http://localhost:8080"); err != nil {
		t.Fatal(err)
	}
	if err := ValidateIssuerURL("http://idp.example.com"); err == nil {
		t.Fatal("expected https requirement")
	}
	if err := ValidateIssuerURL("not-a-url"); err == nil {
		t.Fatal("expected parse error")
	}
}

func TestFetch(t *testing.T) {
	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/.well-known/openid-configuration" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{
			"issuer":                 srvURL,
			"authorization_endpoint": "http://127.0.0.1/auth",
			"token_endpoint":         "http://127.0.0.1/token",
			"userinfo_endpoint":      "http://127.0.0.1/userinfo",
		})
	}))
	defer srv.Close()
	srvURL = srv.URL

	doc, err := Fetch(context.Background(), srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(doc.AuthorizationEndpoint, "/auth") {
		t.Fatalf("auth endpoint: %s", doc.AuthorizationEndpoint)
	}

	if _, err := Fetch(context.Background(), srv.URL+"/missing"); err == nil {
		t.Fatal("expected missing document error")
	}
}

func TestDocumentValidate(t *testing.T) {
	d := &Document{AuthorizationEndpoint: "a", TokenEndpoint: "t"}
	if err := d.Validate(); err == nil {
		t.Fatal("expected missing userinfo")
	}
	d = &Document{
		AuthorizationEndpoint: "https://idp.example.com/auth",
		TokenEndpoint:         "https://idp.example.com/token",
		UserinfoEndpoint:      "http://idp.example.com/userinfo",
	}
	if err := d.Validate(); err == nil {
		t.Fatal("expected http userinfo rejection")
	}
	d.UserinfoEndpoint = "https://169.254.169.254/userinfo"
	if err := d.Validate(); err == nil {
		t.Fatal("expected metadata rejection")
	}
}

func TestValidateIssuerURLHardening(t *testing.T) {
	for _, bad := range []string{
		"https://user:pass@idp.example.com",
		"https://idp.example.com?x=1",
		"https://idp.example.com#frag",
		"https://169.254.169.254",
		"https://0169.254.169.254",
		"https://[::ffff:169.254.169.254]",
		"https://metadata.google.internal.",
		"https://100.100.100.200",
		"https://0.0.0.0",
	} {
		if err := ValidateIssuerURL(bad); err == nil {
			t.Errorf("%q should be rejected", bad)
		}
	}
	if err := ValidateIssuerURL("https://idp.example.com/realms/app"); err != nil {
		t.Errorf("normal issuer rejected: %v", err)
	}
}

func TestFetchIssuerMismatchAndErrorBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{
			"issuer":                 "https://other-idp.example.com",
			"authorization_endpoint": "https://other-idp.example.com/auth",
			"token_endpoint":         "https://other-idp.example.com/token",
			"userinfo_endpoint":      "https://other-idp.example.com/userinfo",
		})
	}))
	defer srv.Close()
	if _, err := Fetch(context.Background(), srv.URL); err == nil {
		t.Fatal("issuer mismatch must be rejected")
	}

	secret := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("internal-secret-detail"))
	}))
	defer secret.Close()
	_, err := Fetch(context.Background(), secret.URL)
	if err == nil {
		t.Fatal("expected discovery error")
	}
	if strings.Contains(err.Error(), "internal-secret-detail") {
		t.Fatalf("discovery error leaked response body: %v", err)
	}
}

func TestValidateIssuerWellKnownSuffix(t *testing.T) {
	d := &Document{Issuer: "https://idp.example.com/realms/app"}
	if err := d.validateIssuer("https://idp.example.com/realms/app/.well-known/openid-configuration"); err != nil {
		t.Fatalf("well-known configured URL should match issuer: %v", err)
	}
	if err := d.validateIssuer("https://idp.example.com/realms/app/"); err != nil {
		t.Fatalf("trailing slash should match: %v", err)
	}
	if err := (&Document{}).validateIssuer("https://idp.example.com"); err == nil {
		t.Fatal("missing issuer must be rejected")
	}
}
