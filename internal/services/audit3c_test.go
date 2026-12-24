package services

import (
	"strings"
	"testing"
)

func TestPrepareComposeRejectsShortFormBuildEscape(t *testing.T) {
	for _, ctx := range []string{"/etc", "../other", "~/x", "git@github.com:acme/app.git"} {
		raw := "services:\n  web:\n    build: " + ctx + "\n"
		if _, _, err := PrepareCompose(raw, PrepareOpts{BaseURL: "http://app.example.com", FQDN: "app.example.com", Network: "dockfin", RouterName: "app-12345678"}); err == nil {
			t.Errorf("short-form build %q accepted", ctx)
		}
	}
	raw := "services:\n  web:\n    build: ./web\n"
	if _, _, err := PrepareCompose(raw, PrepareOpts{BaseURL: "http://app.example.com", FQDN: "app.example.com", Network: "dockfin", RouterName: "app-12345678"}); err != nil {
		t.Errorf("relative short-form build rejected: %v", err)
	}
}

func TestPrepareComposeRejectsVolumeDriverOptsBind(t *testing.T) {
	raw := "services:\n  web:\n    image: nginx\n    volumes: [data:/data]\nvolumes:\n  data:\n    driver: local\n    driver_opts:\n      type: none\n      o: bind\n      device: /etc\n"
	if _, _, err := PrepareCompose(raw, PrepareOpts{BaseURL: "http://app.example.com", FQDN: "app.example.com", Network: "dockfin", RouterName: "app-12345678"}); err == nil {
		t.Fatal("driver_opts bind volume accepted")
	}
	// NFS driver_opts stay allowed.
	raw = "services:\n  web:\n    image: nginx\n    volumes: [data:/data]\nvolumes:\n  data:\n    driver: local\n    driver_opts:\n      type: nfs\n      o: addr=10.0.0.5,rw\n      device: \":/exports/data\"\n"
	if _, _, err := PrepareCompose(raw, PrepareOpts{BaseURL: "http://app.example.com", FQDN: "app.example.com", Network: "dockfin", RouterName: "app-12345678"}); err != nil {
		t.Fatalf("nfs driver_opts rejected: %v", err)
	}
}

func TestPrepareComposeRejectsAdditionalContextsListEscape(t *testing.T) {
	raw := "services:\n  web:\n    build:\n      context: .\n      additional_contexts:\n        - \"shared=/etc\"\n"
	if _, _, err := PrepareCompose(raw, PrepareOpts{BaseURL: "http://app.example.com", FQDN: "app.example.com", Network: "dockfin", RouterName: "app-12345678"}); err == nil {
		t.Fatal("additional_contexts list escape accepted")
	}
}

func TestPreviewSafetyRejectsDriverOptsAndGPUs(t *testing.T) {
	raw := "services:\n  web:\n    image: nginx\n    volumes: [data:/data]\nvolumes:\n  data:\n    driver_opts: {type: none, o: bind, device: /etc}\n"
	if err := CheckPreviewComposeSafety(raw); err == nil {
		t.Fatal("preview driver_opts accepted")
	}
	raw = "services:\n  web:\n    image: nginx\n    gpus: all\n"
	if err := CheckPreviewComposeSafety(raw); err == nil {
		t.Fatal("preview gpus accepted")
	}
	raw = "services:\n  web:\n    build: /etc\n"
	if err := CheckPreviewComposeSafety(raw); err == nil {
		t.Fatal("preview short-form build escape accepted")
	}
	raw = "services:\n  web:\n    image: nginx\n    deploy:\n      resources:\n        reservations:\n          devices: [{capabilities: [gpu]}]\n"
	if err := CheckPreviewComposeSafety(raw); err == nil {
		t.Fatal("preview deploy device reservation accepted")
	}
}

func TestPrepareComposeSizeCap(t *testing.T) {
	raw := "services:\n  web:\n    image: nginx\n# " + strings.Repeat("x", 2<<20) + "\n"
	if _, _, err := PrepareCompose(raw, PrepareOpts{}); err == nil {
		t.Fatal("oversize compose accepted")
	}
}

func TestPrepareComposeStripsTopLevelOwnershipLabels(t *testing.T) {
	raw := "services:\n  web:\n    image: nginx\n    volumes: [data:/data]\nvolumes:\n  data:\n    labels:\n      dockfin.app: victim\n      com.docker.compose.project: dockfin-abcdef12\n      mine: ok\n"
	out, _, err := PrepareCompose(raw, PrepareOpts{BaseURL: "http://app.example.com", FQDN: "app.example.com", Network: "dockfin", RouterName: "app-12345678"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "victim") || strings.Contains(out, "dockfin-abcdef12") {
		t.Fatalf("ownership labels survived:\n%s", out)
	}
	if !strings.Contains(out, "mine: ok") {
		t.Fatalf("benign label dropped:\n%s", out)
	}
}
