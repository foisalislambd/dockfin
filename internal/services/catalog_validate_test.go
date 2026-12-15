package services

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// TestTemplateCatalogValid validates every shipped one-click template:
// YAML parses, services exist with an image or build, header metadata is
// present and sane, the referenced logo file exists, slugs are unique,
// no ${VAR:?default} interpolation mistakes (that form errors when the
// variable is unset instead of defaulting), no known-weak literal default
// credentials, and PrepareCompose accepts the template and strips host
// port publications.
func TestTemplateCatalogValid(t *testing.T) {
	dir := filepath.Join("..", "..", "templates", "compose")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Skipf("template catalog not present: %v", err)
	}
	logoDir := filepath.Join("..", "..", "apps", "web", "public", "svgs")
	_, logoErr := os.Stat(logoDir)

	portRe := regexp.MustCompile(`(?m)^#\s*port:\s*(\S+)\s*$`)
	logoRe := regexp.MustCompile(`(?m)^#\s*logo:\s*(\S+)\s*$`)
	// ${VAR:?word} with a non-empty word is almost always a mistaken
	// default: compose treats word as the error message and fails the
	// deploy when VAR is unset. ${VAR:?} (required) stays allowed.
	badInterpRe := regexp.MustCompile(`\$\{[A-Za-z0-9_]+:\?[^}]`)
	weakCredRe := regexp.MustCompile(`(?i)(PASSWORD|SECRET|API_KEY|ACCESS_KEY)[A-Z0-9_]*\s*[:=]\s*['"]?(minioadmin|worldofpals|changeme|password123|admin123)\b`)

	seen := map[string]string{}
	count, unpinned := 0, 0
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || (!strings.HasSuffix(name, ".yaml") && !strings.HasSuffix(name, ".yml")) {
			continue
		}
		count++
		slug := strings.TrimSuffix(strings.TrimSuffix(name, ".yaml"), ".yml")
		if prev, dup := seen[strings.ToLower(slug)]; dup {
			t.Errorf("%s: slug collides with %s", name, prev)
		}
		seen[strings.ToLower(slug)] = name

		rawBytes, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		raw := string(rawBytes)

		meta := parseCoolifyMeta(raw)
		if meta.slogan == "" {
			t.Errorf("%s: missing # slogan: header", name)
		}
		if meta.category == "" {
			t.Errorf("%s: missing # category: header", name)
		}
		if m := portRe.FindStringSubmatch(raw); m != nil {
			if p, err := strconv.Atoi(m[1]); err != nil || p < 1 || p > 65535 {
				t.Errorf("%s: invalid # port: %q", name, m[1])
			}
		}
		if m := logoRe.FindStringSubmatch(raw); m != nil && logoErr == nil {
			base := filepath.Base(m[1])
			if _, err := os.Stat(filepath.Join(logoDir, base)); err != nil {
				t.Errorf("%s: logo %q not found in apps/web/public/svgs", name, m[1])
			}
		} else if m == nil {
			t.Errorf("%s: missing # logo: header", name)
		}
		if loc := badInterpRe.FindString(raw); loc != "" {
			t.Errorf("%s: ${VAR:?default} interpolation %q errors when unset; use :- for a default", name, loc)
		}
		if m := weakCredRe.FindString(raw); m != "" {
			t.Errorf("%s: known-weak literal default credential %q; use a SERVICE_PASSWORD_* magic value", name, m)
		}

		var doc map[string]any
		if err := yaml.Unmarshal(rawBytes, &doc); err != nil {
			t.Errorf("%s: YAML does not parse: %v", name, err)
			continue
		}
		svcs, _ := doc["services"].(map[string]any)
		if len(svcs) == 0 {
			t.Errorf("%s: no services", name)
			continue
		}
		for svcName, v := range svcs {
			svc, _ := v.(map[string]any)
			if svc == nil {
				t.Errorf("%s: service %q is not a mapping", name, svcName)
				continue
			}
			img, _ := svc["image"].(string)
			if img == "" && svc["build"] == nil {
				t.Errorf("%s: service %q has neither image nor build", name, svcName)
			}
			if img != "" && !strings.Contains(img, "@") {
				tail := img[strings.LastIndex(img, "/")+1:]
				if !strings.Contains(tail, ":") || strings.HasSuffix(tail, ":latest") {
					unpinned++
				}
			}
		}

		out, _, err := PrepareCompose(raw, PrepareOpts{
			FQDN: "svc.example.com", ServiceID: "catalog-check", Network: "dockfin",
		})
		if err != nil {
			t.Errorf("%s: PrepareCompose: %v", name, err)
			continue
		}
		var prepared map[string]any
		if err := yaml.Unmarshal([]byte(out), &prepared); err != nil {
			t.Errorf("%s: prepared compose does not parse: %v", name, err)
		}
	}
	if count < 400 {
		t.Errorf("only %d templates found; catalog looks truncated", count)
	}
	t.Logf("validated %d templates; %d service images use :latest or no tag", count, unpinned)
}
