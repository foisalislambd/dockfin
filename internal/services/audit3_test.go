package services

import (
	"strings"
	"testing"
)

func TestSanitizeComposeHostFileAndClaims(t *testing.T) {
	bad := []string{
		"services:\n  web:\n    image: nginx\n    env_file: /data/dockfin/.env\n",
		"services:\n  web:\n    image: nginx\n    env_file:\n      - path: ../other/.env\n",
		"services:\n  web:\n    image: nginx\n    label_file: ./labels.txt\n",
		"services:\n  web:\n    image: nginx\n    configs:\n      - source: c\n        target: /x\nconfigs:\n  c:\n    file: /etc/shadow\n",
		"services:\n  web:\n    build:\n      context: /data/dockfin\n",
		"services:\n  web:\n    build:\n      context: .\n      ssh: [default]\n",
		"services:\n  web:\n    build:\n      context: .\n      network: host\n",
	}
	for _, doc := range bad {
		if _, _, err := PrepareCompose(doc, PrepareOpts{BaseURL: "http://127.0.0.1"}); err == nil {
			t.Errorf("compose must be rejected:\n%s", doc)
		}
	}

	// Reserved labels and network identity claims are stripped, not fatal.
	out, _, err := PrepareCompose(`services:
  web:
    image: nginx
    labels:
      - caddy_0=victim.example
      - dockfin.app=spoofed
      - com.docker.compose.project=dockfin-abcdef12
      - myapp.tier=web
    networks:
      default:
        aliases: [dockfin, web-alias]
        ipv4_address: 172.18.0.2
        mac_address: 02:42:ac:12:00:02
    extra_hosts:
      - "dockfin:10.0.0.9"
      - "example.internal:10.0.0.10"
`, PrepareOpts{BaseURL: "http://127.0.0.1"})
	if err != nil {
		t.Fatal(err)
	}
	for _, gone := range []string{"caddy_0", "dockfin.app", "com.docker.compose.project", "ipv4_address", "mac_address", "10.0.0.9"} {
		if strings.Contains(out, gone) {
			t.Errorf("sanitized compose still contains %q:\n%s", gone, out)
		}
	}
	for _, kept := range []string{"myapp.tier", "web-alias", "example.internal"} {
		if !strings.Contains(out, kept) {
			t.Errorf("sanitized compose lost %q:\n%s", kept, out)
		}
	}

	// Relative env_file / config file inside the stack stays allowed.
	ok := "services:\n  web:\n    image: nginx\n    env_file: .env\n    configs:\n      - source: c\n        target: /x\nconfigs:\n  c:\n    file: ./config.yml\n"
	if _, _, err := PrepareCompose(ok, PrepareOpts{BaseURL: "http://127.0.0.1"}); err != nil {
		t.Errorf("relative paths must pass: %v", err)
	}
}
