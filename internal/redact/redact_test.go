package redact

import (
	"strings"
	"testing"
)

func TestSecretsRedactsGitHubCloneURL(t *testing.T) {
	in := `fatal: repository 'https://x-access-token:ghs_ABC123secrettoken@github.com/acme/app.git' not found`
	out := Secrets(in)
	if strings.Contains(out, "ghs_ABC123") || strings.Contains(out, "secrettoken") {
		t.Fatalf("token leaked: %q", out)
	}
	if !strings.Contains(out, "x-access-token:***@") {
		t.Fatalf("expected redaction marker, got %q", out)
	}
}

func TestSecretsRedactsUserPass(t *testing.T) {
	in := `clone failed https://user:pAssw0rd@gitlab.com/a/b.git`
	out := Secrets(in)
	if strings.Contains(out, "pAssw0rd") {
		t.Fatalf("password leaked: %q", out)
	}
}

func TestSecretsRedactsDatabaseAndServiceURLs(t *testing.T) {
	for _, in := range []string{
		`connect postgres://dockfin:s3cretpw@postgres:5432/dockfin failed`,
		`redis://default:cachepw@127.0.0.1:6379/0`,
		`amqp://guest:rabbitpw@mq:5672/`,
		`mongodb+srv://admin:m0ngopw@cluster.example.net/db`,
	} {
		out := Secrets(in)
		for _, leak := range []string{"s3cretpw", "cachepw", "rabbitpw", "m0ngopw"} {
			if strings.Contains(out, leak) {
				t.Fatalf("leaked %q in %q", leak, out)
			}
		}
	}
}

func TestSecretsRedactsTokenOnlyURLAndQuery(t *testing.T) {
	out := Secrets(`GET https://ghp_0123456789abcdefghij@github.com/a/b?token=querysecret&x=1`)
	if strings.Contains(out, "ghp_") || strings.Contains(out, "querysecret") {
		t.Fatalf("leaked: %q", out)
	}
	if !strings.Contains(out, "x=1") {
		t.Fatalf("non-secret query lost: %q", out)
	}
}

func TestSecretsRedactsHeadersAndKV(t *testing.T) {
	out := Secrets("Authorization: Basic dXNlcjpwYXNz\nCookie: session=abc123secret\nDOCKFIN_MASTER_KEY=supersecretvalue password=hunter2")
	for _, leak := range []string{"dXNlcjpwYXNz", "abc123secret", "hunter2", "supersecretvalue"} {
		if strings.Contains(out, leak) {
			t.Fatalf("leaked %q in %q", leak, out)
		}
	}
}

func TestSecretsRedactsKnownTokenShapes(t *testing.T) {
	out := Secrets("aws AKIAIOSFODNN7EXAMPLE slack xoxb-1234567890-abcdefghij jwt eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.signaturepart")
	for _, leak := range []string{"AKIA", "xoxb-", "eyJhbGci"} {
		if strings.Contains(out, leak) {
			t.Fatalf("leaked %q in %q", leak, out)
		}
	}
}

func TestSecretsKeepsOrdinaryText(t *testing.T) {
	in := "deployment finished for app web (postgres://dockfin@postgres:5432/dockfin)"
	if out := Secrets(in); out != in {
		t.Fatalf("ordinary text changed: %q", out)
	}
}

func TestSecretsRedactsPrivateKeyBlock(t *testing.T) {
	in := "key:\n-----BEGIN OPENSSH PRIVATE KEY-----\nb3BlbnNzaA==\n-----END OPENSSH PRIVATE KEY-----\ndone"
	out := Secrets(in)
	if strings.Contains(out, "b3BlbnNzaA") || !strings.Contains(out, "done") {
		t.Fatalf("private key leaked: %q", out)
	}
}
