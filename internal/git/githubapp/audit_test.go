package githubapp

import (
	"strings"
	"testing"
)

func TestConvertManifestRejectsMetadataAPI(t *testing.T) {
	for _, api := range []string{
		"http://169.254.169.254/api/v3",
		"http://2852039166/api/v3",
		"https://metadata.google.internal/api/v3",
		"https://api.github.com@evil.example",
		"file:///etc/passwd",
	} {
		if _, err := ConvertManifest(api, "code123"); err == nil {
			t.Fatalf("accepted api url %q", api)
		}
	}
}

func TestAPIURLFromHTMLLabelBoundary(t *testing.T) {
	if got := APIURLFromHTML("https://evilgithub.com"); strings.Contains(got, "api.evilgithub.com") {
		t.Fatalf("evilgithub.com treated as GitHub host: %s", got)
	}
	if got := APIURLFromHTML("https://acme.ghe.com"); got != "https://api.acme.ghe.com" {
		t.Fatalf("ghe cloud: %s", got)
	}
	if got := APIURLFromHTML("https://git.company.internal:8443"); got != "https://git.company.internal:8443/api/v3" {
		t.Fatalf("ghes with port: %s", got)
	}
}

func TestCloneAndSSHURLTokenSafety(t *testing.T) {
	for _, repo := range []string{
		"file:///etc/passwd", "ssh://git@github.com/acme/app.git",
		"https://169.254.169.254/acme/app.git", "ext::sh -c id",
	} {
		if got := CloneURL(repo, "ghs_secret"); strings.Contains(got, "ghs_secret") {
			t.Fatalf("token embedded in %q -> %q", repo, got)
		}
	}
	if got := ToSSHURL("https://169.254.169.254/acme/app.git", "git"); got != "" {
		t.Fatalf("metadata ssh url: %q", got)
	}
	if got := ToSSHURL("git@169.254.169.254:acme/app.git", "git"); got != "" {
		t.Fatalf("metadata scp url: %q", got)
	}
	if got := ToSSHURL("https://github.com:8443/acme/app.git", "git"); got != "ssh://git@github.com:8443/acme/app.git" {
		t.Fatalf("ssh port form: %q", got)
	}
	if got := ToSSHURL("https://github.com/acme/app.git", "-oProxyCommand=id"); got != "" {
		t.Fatalf("option-like ssh user: %q", got)
	}
	if _, err := (&App{APIURL: "https://api.github.com@evil.example"}).checkedAPIBase(); err == nil {
		t.Fatal("userinfo api base accepted")
	}
}
