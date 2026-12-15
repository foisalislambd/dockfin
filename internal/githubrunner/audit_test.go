package githubrunner

import (
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestValidateCPUAndMemoryBounds(t *testing.T) {
	for _, cpu := range []string{"0", "0.0", "0.00"} {
		if err := ValidateCPU(cpu); err == nil {
			t.Fatalf("cpu %q accepted (docker reads it as no limit)", cpu)
		}
	}
	if err := ValidateCPU("0.5"); err != nil {
		t.Fatal(err)
	}
	for _, mem := range []string{"1b", "512k", "5m"} {
		if err := ValidateMemory(mem); err == nil {
			t.Fatalf("memory %q accepted below docker minimum", mem)
		}
	}
	for _, mem := range []string{"6m", "512m", "4G", ""} {
		if err := ValidateMemory(mem); err != nil {
			t.Fatalf("memory %q rejected: %v", mem, err)
		}
	}
}

func TestValidateImageDigestAndMode(t *testing.T) {
	digest := "ghcr.io/actions/actions-runner@sha256:" + strings.Repeat("b", 64)
	if err := ValidateImage(digest); err != nil {
		t.Fatal(err)
	}
	for _, image := range []string{"img:", "a//b", "img/", "--privileged"} {
		if err := ValidateImage(image); err == nil {
			t.Fatalf("image %q accepted", image)
		}
	}
	id := uuid.MustParse("11111111-1111-1111-1111-111111111111")
	if _, err := PrepareArgs(id, "", "privileged", "", ""); err == nil {
		t.Fatal("unknown docker mode accepted by PrepareArgs")
	}
	if _, err := StartArgs(id, "", "privileged", EnvPath(id), "", "", ""); err == nil {
		t.Fatal("unknown docker mode accepted by StartArgs")
	}
}

func TestStartArgsSecretFilesMustBeUnderSecretsDir(t *testing.T) {
	id := uuid.MustParse("11111111-1111-1111-1111-111111111111")
	if _, err := StartArgs(id, "", "none", "/etc/passwd", "", "", ""); err == nil {
		t.Fatal("arbitrary host env file accepted")
	}
	if _, err := StartArgs(id, "", "none", EnvPath(id), "/etc/shadow", "", ""); err == nil {
		t.Fatal("arbitrary host hook file accepted")
	}
	if _, err := StartArgs(id, "", "none", SecretsDir+"/sub/env", "", "", ""); err == nil {
		t.Fatal("nested secret path accepted")
	}
	if _, err := StartArgs(id, "", "none", EnvPath(id), HookFile(id), "", ""); err != nil {
		t.Fatal(err)
	}
}

func TestMatchesGenericStoredLabelsDoNotMatch(t *testing.T) {
	// Labels that bypassed NormalizeLabels must not satisfy the custom-label
	// requirement or register invalid labels with GitHub.
	if Matches([]string{"self-hosted", "linux"}, []string{"self-hosted", "linux"}) {
		t.Fatal("generic-only stored labels matched a generic job")
	}
	if Matches([]string{"bad label!"}, []string{"self-hosted", "bad label!"}) {
		t.Fatal("invalid stored label matched")
	}
	got := RegisteredLabels([]string{"bad label!", "dockfin", "linux"})
	if strings.Join(got, ",") != "self-hosted,linux,dockfin" {
		t.Fatalf("RegisteredLabels = %v", got)
	}
}

func TestJITEnvFileContentRejectsInjection(t *testing.T) {
	for _, encoded := range []string{"", "abc\nLD_PRELOAD=/tmp/x.so", "abc def", "abc;id", strings.Repeat("a", 65537)} {
		if _, err := jitEnvFileContent(encoded); err == nil {
			t.Fatalf("encoded config %q accepted", encoded)
		}
	}
	content, err := jitEnvFileContent("aGVsbG8td29ybGQ=")
	if err != nil || content != "ACTIONS_RUNNER_INPUT_JITCONFIG=aGVsbG8td29ybGQ=\n" {
		t.Fatalf("%q %v", content, err)
	}
}
