package deploy

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dockfin/dockfin/internal/store"
)

func TestStripPublishArgs(t *testing.T) {
	out, stripped := stripPublishArgs([]string{"--network", "dockfin", "-p", "8080:80", "--publish", "9090:90", "-e", "A=1"})
	if !stripped || strings.Join(out, " ") != "--network dockfin -e A=1" {
		t.Fatalf("stripPublishArgs = %v, %v", out, stripped)
	}
}

func TestPublicPreview(t *testing.T) {
	app := &store.Application{IsPRDeploymentsPublicEnabled: true}
	if !publicPreview(Request{App: app, PullRequestID: 3}) {
		t.Error("public PR preview not detected")
	}
	if publicPreview(Request{App: app}) {
		t.Error("production deploy must not be a public preview")
	}
	app.IsPRDeploymentsPublicEnabled = false
	if publicPreview(Request{App: app, PullRequestID: 3}) {
		t.Error("trusted preview must keep production env behaviour")
	}
}

// The askpass credential must only answer prompts for its own
// scheme+host; a submodule server prompting for credentials gets
// nothing.
func TestGitAskpassHostBinding(t *testing.T) {
	dir := t.TempDir()
	token := filepath.Join(dir, "token")
	if err := os.WriteFile(token, []byte("s3cret"), 0o600); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(dir, "askpass.sh")
	if err := os.WriteFile(script, []byte(gitAskpassScript("https", "github.com", "x-access-token", token)), 0o700); err != nil {
		t.Fatal(err)
	}
	run := func(prompt string) (string, error) {
		out, err := exec.Command("sh", script, prompt).Output()
		return string(out), err
	}
	if out, err := run("Password for 'https://x-access-token@github.com': "); err != nil || out != "s3cret" {
		t.Errorf("own-host prompt = %q, %v", out, err)
	}
	if out, err := run("Username for 'https://github.com': "); err != nil || out != "x-access-token" {
		t.Errorf("own-host username = %q, %v", out, err)
	}
	for _, prompt := range []string{
		"Password for 'https://evil.example.com': ",
		"Password for 'http://github.com': ",
		"Password for 'https://github.com.evil.example.com': ",
	} {
		if out, err := run(prompt); err == nil || out != "" {
			t.Errorf("foreign prompt %q leaked %q (err=%v)", prompt, out, err)
		}
	}
}

func TestOwnContainerTargetExcludesPreview(t *testing.T) {
	app := &store.Application{}
	app.ID = [16]byte{0xab, 0xcd, 0xef, 0x12}
	prod := Request{App: app}
	if ownContainerTarget(prod, "dockfin-abcdef12-pr-3-web-1") {
		t.Fatal("production exec target reached PR preview container")
	}
	if !ownContainerTarget(prod, "dockfin-abcdef12-web-1") {
		t.Fatal("production compose unit rejected")
	}
	preview := Request{App: app, PullRequestID: 3}
	if !ownContainerTarget(preview, "dockfin-abcdef12-pr-3-web-1") {
		t.Fatal("preview compose unit rejected")
	}
	if ownContainerTarget(preview, "dockfin-abcdef12-web-1") {
		t.Fatal("preview exec target reached production container")
	}
}

func TestValidNetworkAliasReserved(t *testing.T) {
	for _, a := range []string{"postgres", "redis", "dockfin-updater", "sentinel"} {
		if validNetworkAlias(a) {
			t.Errorf("reserved alias %q accepted", a)
		}
	}
	if !validNetworkAlias("my-api") {
		t.Error("benign alias rejected")
	}
}
