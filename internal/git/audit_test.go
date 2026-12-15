package git

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestValidateRemoteOptionAndNumericMetadata(t *testing.T) {
	bad := []string{
		"ssh://-oProxyCommand=id@github.com/acme/app.git",
		"ssh://git@-oProxyCommand=id/acme/app.git",
		"git@-oProxyCommand=id:acme/app.git",
		"git@github.com@evil.example:acme/app.git",
		"https://2852039166/latest/meta-data",
		"https://0xa9fea9fe/latest",
		"https://0251.0376.0251.0376/latest",
		"https://metadata.google.internal./computeMetadata/v1/",
		"https://metadata.google.com/computeMetadata/v1/",
		"git@[fd00:ec2::254]:acme/app.git",
		"https://github.com:99999/acme/app.git",
		"https://github.com/acme/app.git?token=x",
	}
	for _, raw := range bad {
		if err := ValidateRemote(raw); err == nil {
			t.Fatalf("accepted %q", raw)
		}
	}
	for _, raw := range []string{
		"https://github.com/acme/app.git",
		"ssh://git@github.com/acme/app.git",
		"git@gitlab.internal.example:group/app.git",
		"https://10.0.0.5/acme/app.git", // private self-hosted git stays allowed
	} {
		if err := ValidateRemote(raw); err != nil {
			t.Fatalf("rejected %q: %v", raw, err)
		}
	}
	if !BlockedFetchHost("metadata.google.internal.") || !BlockedFetchHost("2852039166") ||
		BlockedFetchHost("github.com") || BlockedFetchHost("10.0.0.5") {
		t.Fatal("BlockedFetchHost classification wrong")
	}
}

func TestValidateRefRefspecSyntax(t *testing.T) {
	for _, ref := range []string{"main:refs/heads/pwned", "@{upstream}", "a//b", "/main", "main/", "main.lock", ".hidden/x", "a~1", "a^", "a?b", "a*b", "a[b"} {
		if err := ValidateRef(ref); err == nil {
			t.Fatalf("accepted ref %q", ref)
		}
	}
	for _, ref := range []string{"main", "feature/login", "v1.2.3", "HEAD", "refs/heads/main", "0123456789abcdef0123456789abcdef01234567"} {
		if err := ValidateRef(ref); err != nil {
			t.Fatalf("rejected ref %q: %v", ref, err)
		}
	}
}

func TestVerifyGitHubSignatureEmptySecret(t *testing.T) {
	body := []byte(`{"ref":"refs/heads/main"}`)
	mac := hmac.New(sha256.New, []byte(""))
	mac.Write(body)
	sig := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	if VerifyGitHubSignature("", body, sig) {
		t.Fatal("empty-secret HMAC accepted")
	}
}

func TestReadBodyOversizeAndNil(t *testing.T) {
	req := &http.Request{Body: io.NopCloser(strings.NewReader(strings.Repeat("x", MaxWebhookBody+1)))}
	if _, err := ReadBody(req); err == nil {
		t.Fatal("oversized body accepted (silently truncated)")
	}
	if _, err := ReadBody(nil); err == nil {
		t.Fatal("nil request accepted")
	}
	if _, err := ReadBody(&http.Request{}); err == nil {
		t.Fatal("nil body accepted")
	}
}

func TestParseWebhookNilRequestAndTagRef(t *testing.T) {
	if _, err := ParseWebhook("github", nil, []byte(`{"ref":"refs/tags/v1"}`)); err == nil {
		t.Fatal("nil request with no event header should error, not panic or succeed")
	}

	req := &http.Request{Header: http.Header{}}
	req.Header.Set("X-GitHub-Event", "push")
	ev, err := ParseWebhook("github", req, []byte(`{"ref":"refs/tags/main","after":"abc","repository":{"full_name":"acme/web"}}`))
	if err != nil {
		t.Fatal(err)
	}
	if ev.Branch == "main" {
		t.Fatal("tag push reported as branch main")
	}
}

func TestParseWebhookForkDetection(t *testing.T) {
	// GitHub: deleted fork (head.repo null) must fail closed.
	req := &http.Request{Header: http.Header{}}
	req.Header.Set("X-GitHub-Event", "pull_request")
	ev, err := ParseWebhook("github", req, []byte(`{"action":"opened","number":1,"repository":{"id":1,"full_name":"acme/app"},"pull_request":{"head":{"ref":"f","sha":"aaa","repo":null},"base":{"ref":"main"},"author_association":"NONE"}}`))
	if err != nil || !ev.IsFork {
		t.Fatalf("github deleted fork: %+v %v", ev, err)
	}
	// GitLab: differing source/target project is a fork MR.
	req = &http.Request{Header: http.Header{}}
	req.Header.Set("X-Gitlab-Event", "Merge Request Hook")
	ev, err = ParseWebhook("gitlab", req, []byte(`{"object_kind":"merge_request","project":{"path_with_namespace":"acme/app"},"object_attributes":{"action":"open","iid":9,"source_project_id":99,"target_project_id":1,"source_branch":"f","target_branch":"main","last_commit":{"id":"aaa"}}}`))
	if err != nil || !ev.IsFork {
		t.Fatalf("gitlab fork MR: %+v %v", ev, err)
	}
	ev, err = ParseWebhook("gitlab", req, []byte(`{"object_kind":"merge_request","project":{"path_with_namespace":"acme/app"},"object_attributes":{"action":"open","iid":9,"source_project_id":1,"target_project_id":1,"source_branch":"f","target_branch":"main","last_commit":{"id":"aaa"}}}`))
	if err != nil || ev.IsFork {
		t.Fatalf("gitlab same-project MR: %+v %v", ev, err)
	}
	// Bitbucket: differing source repository is a fork PR.
	req = &http.Request{Header: http.Header{}}
	req.Header.Set("X-Event-Key", "pullrequest:created")
	ev, err = ParseWebhook("bitbucket", req, []byte(`{"repository":{"full_name":"acme/app"},"pullrequest":{"id":11,"title":"t","source":{"repository":{"full_name":"outsider/app"},"branch":{"name":"f"},"commit":{"hash":"aaa"}},"destination":{"branch":{"name":"main"}}}}`))
	if err != nil || !ev.IsFork {
		t.Fatalf("bitbucket fork PR: %+v %v", ev, err)
	}
}

func TestNormalizeRepoFullNameDottedGroup(t *testing.T) {
	if got := NormalizeRepoFullName("my.group/sub/repo"); got != "my.group/sub/repo" {
		t.Fatalf("dotted group stripped: %q", got)
	}
	if RepoNamesMatch("my.group/sub/repo", "sub/repo") {
		t.Fatal("different repositories collide after normalization")
	}
	if got := NormalizeRepoFullName("github.com/owner/repo"); got != "owner/repo" {
		t.Fatalf("known host leftover: %q", got)
	}
}
