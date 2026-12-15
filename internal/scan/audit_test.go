package scan

import (
	"context"
	"testing"
)

func TestParseRepoHostConfusion(t *testing.T) {
	bad := []string{
		"https://github.com@evil.example/acme/web", // userinfo disguises host
		"https://user:pass@github.com/acme/web",
		"file:///acme/web",
		"ftp://github.com/acme/web",
		"https://github.com:8443/acme/web", // port would be dropped, token to :443
		"https://2852039166/acme/web",
		"https://metadata.google.internal./acme/web",
		"git@github.com@evil.example:acme/web",
		"https://github.com/acme%2Fevil/web",
		"acme/web?token=x",
		"@evil.example/web",
	}
	for _, raw := range bad {
		if _, err := ParseRepo(raw); err == nil {
			t.Fatalf("accepted %q", raw)
		}
	}
	got, err := ParseRepo("https://GitHub.COM./acme/web.git")
	if err != nil || got.Host != "github.com" {
		t.Fatalf("trailing-dot github host: %+v %v", got, err)
	}
	got, err = ParseRepo("https://gitlab.example.com/group/.github")
	if err != nil || got.Name != ".github" {
		t.Fatalf(".github repo: %+v %v", got, err)
	}
}

func TestListPathsRejectsConfusedHost(t *testing.T) {
	for _, host := range []string{"github.com@evil.example", "evil.example/path", "2852039166", "100.64.0.1"} {
		if _, err := ListPaths(context.Background(), Repo{Host: host, Owner: "o", Name: "n"}, "main", "token"); err == nil {
			t.Fatalf("accepted host %q", host)
		}
	}
}
