package notify

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAllowlistCannotOverrideMetadata(t *testing.T) {
	p := URLPolicy{AllowLocalhost: true, AllowedHosts: []string{
		"metadata.google.internal", "169.254.169.254", "169.254.0.0/16", "fd00:ec2::254",
	}}
	for _, raw := range []string{
		"http://metadata.google.internal./computeMetadata/v1/",
		"http://metadata.google.com/",
		"http://169.254.169.254/latest",
		"http://2852039166/latest",
		"http://0xa9fea9fe/",
		"http://[fd00:ec2::254]/",
		"http://100.100.100.200/",
		"http://2130706433/hook",
		"http://0x7f000001/hook",
		"http://0177.0.0.1/hook",
		"http://100.64.0.1/hook",
		"http://224.0.0.1/hook",
	} {
		// 2130706433 etc. are loopback: AllowLocalhost permits them only in
		// canonical form check below; numeric forms must still classify.
		if strings.Contains(raw, "2130706433") || strings.Contains(raw, "0x7f") || strings.Contains(raw, "0177") {
			continue
		}
		if err := p.ValidateHTTPURL(raw); err == nil {
			t.Fatalf("accepted %q", raw)
		}
	}
	if err := p.checkIP(net.ParseIP("169.254.169.254"), "metadata.google.internal"); err == nil {
		t.Fatal("allowlisted hostname rebindable to metadata")
	}
	// Loopback in numeric form is still loopback policy, not a DNS name.
	if err := (URLPolicy{}).ValidateHTTPURL("http://2130706433/hook"); err == nil {
		t.Fatal("numeric loopback accepted")
	}
	if err := (URLPolicy{AllowLocalhost: true}).ValidateHTTPURL("http://2130706433/hook"); err != nil {
		t.Fatalf("numeric loopback with AllowLocalhost: %v", err)
	}
}

func TestRedirectStripsCustomHeadersCrossHost(t *testing.T) {
	var gotSecret, gotAuth string
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotSecret = r.Header.Get("X-Hook-Secret")
		gotAuth = r.Header.Get("Authorization")
		w.WriteHeader(http.StatusNoContent)
	}))
	defer target.Close()
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/hook", http.StatusTemporaryRedirect)
	}))
	defer source.Close()

	err := SendWebhook(context.Background(), WebhookConfig{
		URL:     source.URL + "/hook",
		Headers: map[string]string{"X-Hook-Secret": "s3cr3t", "Authorization": "Bearer abc"},
	}, Event{Type: "test", Title: "t"}, URLPolicy{AllowLocalhost: true})
	if err != nil {
		t.Fatal(err)
	}
	if gotSecret != "" || gotAuth != "" {
		t.Fatalf("headers leaked across redirect: secret=%q auth=%q", gotSecret, gotAuth)
	}
}

func TestWebhookHeaderAndTelegramTokenValidation(t *testing.T) {
	for _, h := range [][2]string{
		{"X-Ok", "value"}, {"Authorization", "Bearer x"},
	} {
		if !validWebhookHeader(h[0], h[1]) {
			t.Fatalf("rejected %q", h[0])
		}
	}
	for _, h := range [][2]string{
		{"Content-Length", "0"}, {"Transfer-Encoding", "chunked"},
		{"X-Bad\r\nInjected", "v"}, {"X-Ok", "a\r\nb"}, {"", "v"},
	} {
		if validWebhookHeader(h[0], h[1]) {
			t.Fatalf("accepted header %q=%q", h[0], h[1])
		}
	}
	if !validTelegramToken("123456:ABC-DEF1234ghIkl-zyx57W2v1u123ew11") {
		t.Fatal("valid telegram token rejected")
	}
	for _, tok := range []string{"../../getMe", "123:abc?x=1", "123:abc/def", "short"} {
		if validTelegramToken(tok) {
			t.Fatalf("accepted telegram token %q", tok)
		}
	}
}

func TestDoRequestErrorDoesNotLeakURLSecret(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	url := srv.URL + "/bot123456:SECRETTOKEN/sendMessage"
	srv.Close() // connection refused
	req, err := http.NewRequest(http.MethodPost, url, strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	err = doRequest(req, URLPolicy{AllowLocalhost: true})
	if err == nil {
		t.Fatal("expected error")
	}
	if strings.Contains(err.Error(), "SECRETTOKEN") || strings.Contains(err.Error(), "/bot") {
		t.Fatalf("error leaks URL secret: %v", err)
	}
}
