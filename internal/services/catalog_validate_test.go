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

// floatingImageTag reports whether a tag moves under the installer:
// no tag, or a channel tag (latest, main, stable, alpine, release, ...).
// Major-only tags such as postgres:16 or redis:7-alpine are not floating
// by this definition; they stay inside one major line. Keep this in sync
// with FLOATING/is_floating in scripts/pin-template-images.py.
func floatingImageTag(tag string) bool {
	switch strings.ToLower(tag) {
	case "", "latest", "main", "master", "dev", "develop", "nightly",
		"edge", "stable", "rolling", "canary", "alpine", "prod",
		"production", "release", "current", "default", "head", "trunk",
		"snapshot":
		return true
	}
	t := strings.ToLower(tag)
	return strings.HasSuffix(t, "-latest") || strings.HasPrefix(t, "latest-") ||
		strings.HasSuffix(t, "-stable") || strings.HasSuffix(t, "-main")
}

// imagePinAllowlist reads templates/image-pin-allowlist.txt: image refs
// that scripts/pin-template-images.py could not pin to a verified
// version tag, one per line with the reason after '#'.
func imagePinAllowlist(t *testing.T) map[string]bool {
	t.Helper()
	allow := map[string]bool{}
	raw, err := os.ReadFile(filepath.Join("..", "..", "templates", "image-pin-allowlist.txt"))
	if err != nil {
		t.Logf("no image pin allowlist: %v", err)
		return allow
	}
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		ref, _, _ := strings.Cut(line, "#")
		allow[strings.TrimSpace(ref)] = true
	}
	return allow
}

// TestTemplateCatalogValid validates every shipped one-click template:
// YAML parses, services exist with an image or build, header metadata is
// present and sane, the referenced logo file exists, slugs are unique,
// no ${VAR:?default} interpolation mistakes (that form errors when the
// variable is unset instead of defaulting), no known-weak literal default
// credentials, image tags are pinned to a version (floating tags fail
// unless allowlisted with a reason in templates/image-pin-allowlist.txt),
// and PrepareCompose accepts the template and strips host port
// publications.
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
	weakCredRe := regexp.MustCompile(`(?i)(PASSWORD|SECRET|TOKEN|API_KEY|ACCESS_KEY)[A-Z0-9_]*\s*[:=][^\n]*?(minioadmin|edd1c9f034335f136f87ad84b625c8f1|worldofpals|changeme|password123|admin123|unleash-insecure|mypassword|do-not-use-this-secret)\b|AUTH_PASSWORD=\$\{AUTH_PASSWORD:-test\}|WA_BUSINESS_TOKEN_WEBHOOK=\$\{WA_BUSINESS_TOKEN_WEBHOOK:-evolution\}`)

	seen := map[string]string{}
	count, unpinned := 0, 0
	pinAllow := imagePinAllowlist(t)
	unpinnedRefs := map[string]bool{}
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
				// Tag is after the last ':' past the last '/'; an
				// interpolation default (${VAR:-tag}) counts as the tag.
				tag := ""
				if tail := img[strings.LastIndex(img, "/")+1:]; strings.Contains(tail, ":") {
					tag = tail[strings.Index(tail, ":")+1:]
					tag = strings.TrimPrefix(tag, "${")
					if i := strings.Index(tag, ":-"); i >= 0 {
						tag = tag[i+2:]
					} else if i := strings.Index(tag, "-"); i >= 0 && strings.Contains(tag, "}") {
						tag = tag[i+1:]
					}
					tag = strings.TrimSuffix(tag, "}")
				}
				if floatingImageTag(tag) {
					unpinned++
					unpinnedRefs[img] = true
					if !pinAllow[img] {
						t.Errorf("%s: service %q image %q uses a floating tag; pin it with scripts/pin-template-images.py or allowlist it with a reason", name, svcName, img)
					}
				}
			}
		}

		out, _, err := PrepareCompose(raw, PrepareOpts{
			FQDN: "svc.example.com", ServiceID: "catalog-check", Network: "dockfin",
			InternalNetwork: "dockfin-env-11111111-2222-3333-4444-555555555555",
		})
		if err != nil {
			t.Errorf("%s: PrepareCompose: %v", name, err)
			continue
		}
		var prepared map[string]any
		if err := yaml.Unmarshal([]byte(out), &prepared); err != nil {
			t.Errorf("%s: prepared compose does not parse: %v", name, err)
			continue
		}
		// Tenant isolation: the per-environment network must be declared
		// external in every prepared stack, and at most one service (the
		// proxy-facing one) may join the shared ingress network.
		nets, _ := prepared["networks"].(map[string]any)
		if _, ok := nets["dockfin-env-11111111-2222-3333-4444-555555555555"]; !ok {
			t.Errorf("%s: prepared compose lacks environment network declaration", name)
		}
		sharedJoins := 0
		if svcs, _ := prepared["services"].(map[string]any); svcs != nil {
			for _, svcAny := range svcs {
				svc, _ := svcAny.(map[string]any)
				switch n := svc["networks"].(type) {
				case []any:
					for _, e := range n {
						if e == "dockfin" {
							sharedJoins++
						}
					}
				case map[string]any:
					if _, ok := n["dockfin"]; ok {
						sharedJoins++
					}
				}
			}
		}
		if sharedJoins > 1 {
			t.Errorf("%s: %d services join shared ingress network, want at most 1", name, sharedJoins)
		}
	}
	if count < 400 {
		t.Errorf("only %d templates found; catalog looks truncated", count)
	}
	for ref := range pinAllow {
		if !unpinnedRefs[ref] {
			t.Errorf("stale image-pin allowlist entry %q: no longer an unpinned catalog image; remove it", ref)
		}
	}
	t.Logf("validated %d templates; %d service images use a floating tag (%d unique refs, all allowlisted)", count, unpinned, len(unpinnedRefs))
}
