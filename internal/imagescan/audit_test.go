package imagescan

import (
	"net/url"
	"strings"
	"testing"
)

func TestValidImageRefSchemeAndShape(t *testing.T) {
	for _, ref := range []string{
		"dir:/etc", "file:/secret", "sbom:/tmp/x.json", "example.com:abc/app",
		"nginx:", "org//app", "org/./app", "nginx@sha256:abc",
		"nginx@sha256:" + strings.Repeat("a", 63),
		"org/app:tag:extra", "-nginx", "nginx:bad tag",
	} {
		if ValidImageRef(ref) {
			t.Fatalf("accepted image ref %q", ref)
		}
	}
	for _, ref := range []string{
		"nginx", "nginx:1.27", "ghcr.io/org/app:1.2",
		"localhost:5000/org/app:latest",
		"nginx@sha256:" + strings.Repeat("a", 64),
	} {
		if !ValidImageRef(ref) {
			t.Fatalf("rejected image ref %q", ref)
		}
	}
}

func TestNextPageURLSameOriginOnly(t *testing.T) {
	current, _ := url.Parse("https://registry.example/v2/org/app/tags/list")
	if got := nextPageURL(current, `<https://evil.example/v2/org/app/tags/list?page=2>; rel="next"`); got != "" {
		t.Fatalf("off-origin next link accepted: %s", got)
	}
	if got := nextPageURL(current, `<http://registry.example/v2/org/app/tags/list?page=2>; rel="next"`); got != "" {
		t.Fatalf("downgrade next link accepted: %s", got)
	}
	if got := nextPageURL(current, `</v2/org/app/tags/list?page=2>; rel="next"`); got != "https://registry.example/v2/org/app/tags/list?page=2" {
		t.Fatalf("relative next link: %s", got)
	}
}

func TestTokenRealmValidation(t *testing.T) {
	for _, realm := range []string{
		"http://auth.example/token", "https://169.254.169.254/token",
		"https://2852039166/token", "https://user:pass@auth.example/token",
		"https://10.0.0.5/token", "file:///etc/passwd",
	} {
		if err := validateTokenRealm(realm); err == nil {
			t.Fatalf("accepted realm %q", realm)
		}
	}
	for _, realm := range []string{"https://auth.docker.io/token", "http://127.0.0.1:5000/token"} {
		if err := validateTokenRealm(realm); err != nil {
			t.Fatalf("rejected realm %q: %v", realm, err)
		}
	}
	realm, service, scope := parseChallenge(`Bearer realm="https://auth.example/token?a=1,b=2",service="registry",scope="repository:org/app:pull"`)
	if realm != "https://auth.example/token?a=1,b=2" || service != "registry" || scope != "repository:org/app:pull" {
		t.Fatalf("challenge parse: %q %q %q", realm, service, scope)
	}
}
