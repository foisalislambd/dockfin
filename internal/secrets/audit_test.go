package secrets

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestValidateBaseURLMetadataVariants(t *testing.T) {
	for _, raw := range []string{
		"http://100.100.100.200/latest/meta-data/",  // Alibaba metadata, CGNAT space
		"http://[fd00:ec2::254]/latest/meta-data/",  // AWS IMDS IPv6, ULA space
		"http://2852039166/latest/meta-data/",       // 169.254.169.254 as one number
		"http://0xa9fea9fe/latest/meta-data/",       // hex form
		"http://169.254.43518/latest/meta-data/",    // inet_aton short form
		"http://0169.254.169.254/latest/meta-data/", // leading zeros
		"https://metadata.goog/computeMetadata/v1/",
		"https://vault.example:99999/",
		"http://8.8.8.8:8200/", // plain http to a public address leaks the token
	} {
		if _, err := ValidateBaseURL(raw); err == nil {
			t.Fatalf("accepted %q", raw)
		}
	}
	if _, err := ValidateBaseURL("https://8.8.8.8:8200/"); err != nil {
		t.Fatalf("https public vault rejected: %v", err)
	}
	// 010 is octal for 8 under inet_aton, so this is a public address:
	// plain http must be refused and https canonicalizes to 8.0.0.1.
	if _, err := ValidateBaseURL("http://010.0.0.1:8200/"); err == nil {
		t.Fatalf("octal public IP over http accepted")
	}
	got, err := ValidateBaseURL("https://010.0.0.1:8200/")
	if err != nil || got != "https://8.0.0.1:8200" {
		t.Fatalf("IP literal not canonicalized: %q %v", got, err)
	}
	if _, err := ValidateBaseURL("http://100.101.102.103:8200/"); err != nil {
		t.Fatalf("CGNAT (Tailscale) vault over http rejected: %v", err)
	}
}

func TestProviderErrorRedactionAndControls(t *testing.T) {
	msg := providerError(403, []byte("{\"message\":\"bad token tok-secret-123\\r\\nFORGED log line\"}"))
	if strings.ContainsAny(msg, "\r\n") {
		t.Fatalf("control chars kept: %q", msg)
	}
	msg = redactSecrets(msg, "tok-secret-123", map[string]string{"X-Vault-Token": "vault-secret-456"})
	if strings.Contains(msg, "tok-secret-123") {
		t.Fatalf("token echoed: %q", msg)
	}
}

func TestDoJSONOversizedAndEchoedToken(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "big") {
			_, _ = w.Write(make([]byte, maxBody+1))
			return
		}
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"message":"denied for tok-secret-123"}`))
	}))
	t.Cleanup(srv.Close)
	client := httpClient(5*time.Second, true)
	if _, err := doJSON(context.Background(), client, http.MethodGet, srv.URL+"/big", "tok-secret-123", "bearer", nil, nil); err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("oversized body: %v", err)
	}
	_, err := doJSON(context.Background(), client, http.MethodGet, srv.URL+"/no", "tok-secret-123", "bearer", nil, nil)
	if err == nil || strings.Contains(err.Error(), "tok-secret-123") {
		t.Fatalf("echoed token leaked: %v", err)
	}
}

func TestHTTPClientPrivatePolicy(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(srv.Close)
	// Public-API policy: loopback destination refused at dial time.
	if _, err := doJSON(context.Background(), httpClient(5*time.Second, false), http.MethodGet, srv.URL, "", "", nil, nil); err == nil {
		t.Fatal("loopback dial allowed under public policy")
	}
	if _, err := doJSON(context.Background(), httpClient(5*time.Second, true), http.MethodGet, srv.URL, "", "", nil, nil); err != nil {
		t.Fatalf("loopback dial refused under private policy: %v", err)
	}
}

func TestFetchPayloadShapesAndNumericPrecision(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "/secrets/download"):
			_, _ = w.Write([]byte(`{"PIN":9007199254740993}`))
		case strings.Contains(r.URL.Path, "/login"):
			_, _ = w.Write([]byte(`{"accessToken":"access"}`))
		case strings.Contains(r.URL.Path, "/api/v4/secrets"):
			_, _ = w.Write([]byte(`{"unexpected":true}`))
		case strings.Contains(r.URL.Path, "/v1/team/secret/data/app"):
			_, _ = w.Write([]byte(`{"data":{"metadata":{}}}`)) // no data.data
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	prev := dopplerAPI
	dopplerAPI = srv.URL
	t.Cleanup(func() { dopplerAPI = prev })
	ctx := context.Background()

	got, err := Fetch(ctx, "doppler", "tok", Metadata{}, Settings{})
	if err != nil || got["PIN"] != "9007199254740993" {
		t.Fatalf("numeric secret rounded: %#v %v", got, err)
	}
	if _, err := Fetch(ctx, "infisical", "csecret", Metadata{BaseURL: srv.URL, ClientID: "cid"}, Settings{ProjectID: "p", Environment: "prod"}); err == nil {
		t.Fatal("infisical payload without secrets accepted as empty")
	}
	// Nested Vault mount must reach /v1/team/secret/data/app, and a
	// response without data.data is an error, not zero secrets.
	if _, err := Fetch(ctx, "vault", "tok", Metadata{BaseURL: srv.URL}, Settings{Mount: "team/secret", Path: "app"}); err == nil || !strings.Contains(err.Error(), "unexpected") {
		t.Fatalf("vault missing data: %v", err)
	}
	if _, err := Fetch(ctx, "vault", "  ", Metadata{BaseURL: srv.URL}, Settings{Path: "app"}); err == nil {
		t.Fatal("empty vault token accepted")
	}
	if err := Validate(ctx, "doppler", "  ", Metadata{}); err == nil {
		t.Fatal("empty doppler token validated")
	}
}

func TestNormalizeSettingsDotDotSegments(t *testing.T) {
	if _, err := NormalizeSettings("vault", Settings{Mount: "secret", Path: "app/..hidden"}); err != nil {
		t.Fatalf("..hidden rejected: %v", err)
	}
	if _, err := NormalizeSettings("vault", Settings{Mount: "team/secret", Path: "app"}); err != nil {
		t.Fatalf("nested mount rejected: %v", err)
	}
	if _, err := NormalizeSettings("vault", Settings{Mount: "secret", Path: "app\\..\\root"}); err == nil {
		t.Fatal("backslash path accepted")
	}
	if _, err := NormalizeMeta("vault", Metadata{BaseURL: "http://127.0.0.1:8200", Namespace: "a\tb"}); err == nil {
		t.Fatal("control char namespace accepted")
	}
}

func TestFetchTotalTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(600 * time.Millisecond)
		if strings.Contains(r.URL.Path, "/login") {
			_, _ = w.Write([]byte(`{"accessToken":"access"}`))
			return
		}
		_, _ = w.Write([]byte(`{"secrets":[]}`))
	}))
	t.Cleanup(srv.Close)
	// Login (600ms) + fetch (600ms) exceeds the 1s total budget even
	// though each request alone fits.
	_, err := Fetch(context.Background(), "infisical", "csecret",
		Metadata{BaseURL: srv.URL, ClientID: "cid", TimeoutSeconds: 1},
		Settings{ProjectID: "p", Environment: "prod"})
	if err == nil {
		t.Fatal("fetch exceeded total timeout budget")
	}
}

func TestBlockedIPNAT64Metadata(t *testing.T) {
	for _, s := range []string{"64:ff9b::a9fe:a9fe", "64:ff9b:1::a9fe:a9fe", "169.254.169.254", "fd00:ec2::254"} {
		if !blockedIP(net.ParseIP(s)) {
			t.Errorf("blockedIP(%s) = false, want true", s)
		}
	}
	if _, err := ValidateBaseURL("https://[64:ff9b::a9fe:a9fe]"); err == nil {
		t.Error("NAT64 metadata base URL accepted")
	}
}
