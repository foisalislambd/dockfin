package deploy

import "testing"

func TestNormalizeHTTPSRepo(t *testing.T) {
	if got := normalizeHTTPSRepo("acme/app", "https://github.com"); got != "https://github.com/acme/app.git" {
		t.Fatalf("got %s", got)
	}
	if got := normalizeHTTPSRepo("https://github.com/acme/app.git", ""); got != "https://github.com/acme/app.git" {
		t.Fatalf("passthrough https got %s", got)
	}
	if got := normalizeHTTPSRepo("git@github.com:acme/app.git", ""); got != "git@github.com:acme/app.git" {
		t.Fatalf("passthrough ssh got %s", got)
	}
}

func TestRepoHostMatchesSource(t *testing.T) {
	ok := []struct{ repo, html string }{
		{"https://github.com/acme/app.git", "https://github.com"},
		{"https://github.com/acme/app.git", ""},
		{"https://ghe.example.com/acme/app.git", "https://ghe.example.com"},
		{"http://ghe.example.com/acme/app.git", "http://ghe.example.com"},
	}
	for _, c := range ok {
		if err := repoHostMatchesSource(c.repo, c.html); err != nil {
			t.Fatalf("%s vs %s: %v", c.repo, c.html, err)
		}
	}
	bad := []struct{ repo, html string }{
		{"https://evil.example/acme/app.git", "https://github.com"},
		{"http://github.com/acme/app.git", "https://github.com"},
		{"https://github.com.evil.example/acme/app.git", "https://github.com"},
		{"git@github.com:acme/app.git", "https://github.com"},
		{"https://ghe.example.com:8443/acme/app.git", "https://ghe.example.com"},
	}
	for _, c := range bad {
		if err := repoHostMatchesSource(c.repo, c.html); err == nil {
			t.Fatalf("%s vs %s: expected mismatch error", c.repo, c.html)
		}
	}
	if got := normalizeHTTPSRepo("acme/app", ""); got != "https://github.com/acme/app.git" {
		t.Fatalf("shorthand default host: %s", got)
	}
	if got := normalizeHTTPSRepo("ssh://git@example.com/acme/app.git", ""); got != "ssh://git@example.com/acme/app.git" {
		t.Fatalf("ssh passthrough: %s", got)
	}
}
