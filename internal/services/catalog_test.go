package services

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestShippedTemplatesAndSwarmPrepare(t *testing.T) {
	t.Setenv("DOCKFIN_TEMPLATES_DIR", filepath.Join("..", "..", "templates", "compose"))
	mu.Lock()
	loaded = false
	mu.Unlock()

	list := ListTemplates()
	if len(list) < 3 {
		t.Fatalf("templates %d", len(list))
	}
	for _, item := range list {
		if item.Name == "" || item.Type == "" {
			t.Fatalf("blank template %+v", item)
		}
		got, err := GetTemplate(item.Type)
		if err != nil || !strings.Contains(got.Compose, "services:") && !strings.Contains(got.Compose, "image:") {
			t.Fatalf("%s: %v compose %q", item.Type, err, got.Compose)
		}
	}
	if _, err := GetTemplate("not-a-real-template"); err == nil {
		t.Fatal("missing template accepted")
	}

	raw := "services:\n  web:\n    image: nginx:alpine\n    ports:\n      - 8080:80\n    volumes:\n      - data:/var/lib\nvolumes:\n  data: {}\n"
	out, env, err := PrepareCompose(raw, PrepareOpts{
		FQDN: "web.example.com", ServiceID: "web", Network: "dockfin",
		SwarmReplicas: 2, SwarmWorkersOnly: true,
		SwarmPlacementConstraints: []string{"node.role==worker", " "},
		GPUEnabled:                true, GPUCount: 1, RestartPolicy: "unless-stopped", StopGracePeriodSec: 20,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "replicas") || !strings.Contains(out, "worker") {
		t.Fatalf("swarm block missing:\n%s", out)
	}
	if !strings.Contains(out, "nginx") {
		t.Fatal(out)
	}
	if !hasTopLevelVolumes(out) {
		t.Fatalf("volumes dropped:\n%s", out)
	}
	_ = env
}

// `# ignore: true` templates are hidden from the catalog listing but stay
// resolvable by type, so services created from one before it was ignored
// (or via the API directly) keep working.
func TestIgnoredTemplatesHiddenFromCatalogList(t *testing.T) {
	dir := t.TempDir()
	write := func(name, header string) {
		body := header + "# slogan: test\n# category: test\nservices:\n  app:\n    image: example/app:1\n"
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("shown.yaml", "")
	write("hidden.yaml", "# ignore: true\n")
	write("also-shown.yaml", "# ignore: false\n")

	t.Setenv("DOCKFIN_TEMPLATES_DIR", dir)
	mu.Lock()
	loaded = false
	mu.Unlock()
	t.Cleanup(func() {
		mu.Lock()
		loaded = false
		mu.Unlock()
	})

	for _, item := range ListTemplates() {
		if item.Type == "hidden" {
			t.Fatal("ignored template listed in catalog")
		}
	}
	got, err := GetTemplate("hidden")
	if err != nil {
		t.Fatalf("ignored template must stay resolvable: %v", err)
	}
	if !got.Ignored || !strings.Contains(got.Compose, "example/app:1") {
		t.Fatalf("ignored template lost its compose: %+v", got)
	}
	if meta := parseCoolifyMeta("# ignore: TRUE\n# slogan: x\nservices:\n"); !meta.ignore {
		t.Fatal("ignore header not parsed case-insensitively")
	}
}
