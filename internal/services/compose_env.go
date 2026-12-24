package services

import (
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"
)

// ComposeEnvRef is a docker-compose ${VAR} reference surfaced in Environment Variables.
type ComposeEnvRef struct {
	Key     string
	Value   string // default from :- / - ; empty for bare ${VAR} or :?
	Comment string // error text from :? / ?
	// Buildtime is true only when the reference appears in build.args.
	// A runtime `environment` reference must not become a build arg:
	// build args persist in image history, so a runtime secret synced
	// as buildtime leaks to anyone who can pull the image.
	Buildtime bool
}

// ComposeEnvForUI extracts env keys from compose `environment` and `build.args`
// (Coolify applicationParser): ${VAR}, ${VAR:-default}, ${VAR:?msg}, $VAR.
// Magic SERVICE_* keys are excluded (handled by CoolifyEnvForUI).
func ComposeEnvForUI(raw string) map[string]ComposeEnvRef {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	var doc map[string]any
	if err := yaml.Unmarshal([]byte(raw), &doc); err != nil || doc == nil {
		return nil
	}
	services, _ := doc["services"].(map[string]any)
	if services == nil {
		return nil
	}
	out := map[string]ComposeEnvRef{}
	for _, svcAny := range services {
		svc, ok := svcAny.(map[string]any)
		if !ok {
			continue
		}
		for _, entry := range environmentEntries(svc["environment"]) {
			mergeComposeEnvEntry(out, entry, false)
		}
		if build, ok := svc["build"].(map[string]any); ok {
			for _, entry := range environmentEntries(build["args"]) {
				mergeComposeEnvEntry(out, entry, true)
			}
		}
	}
	return out
}

type composeEnvEntry struct {
	Key   string // compose map key when known (list bare KEY, or map key)
	Value string // raw value string (may contain ${...})
}

func mergeComposeEnvEntry(dst map[string]ComposeEnvRef, entry composeEnvEntry, buildtime bool) {
	val := strings.TrimSpace(entry.Value)
	// Coolify: KEY: $SERVICE_… creates the compose KEY so the UI shows the wrapper.
	if entry.Key != "" && strings.HasPrefix(val, "$SERVICE_") && isEnvIdent(entry.Key) && !strings.HasPrefix(entry.Key, "SERVICE_") {
		mergeComposeEnvRefs(dst, []ComposeEnvRef{{Key: entry.Key, Value: val, Buildtime: buildtime}})
	}
	refs := extractComposeVarRefs(val)
	for i := range refs {
		refs[i].Buildtime = buildtime
	}
	mergeComposeEnvRefs(dst, refs)
	if entry.Key != "" && (val == "" || val == "${"+entry.Key+"}" || val == "$"+entry.Key) {
		// Bare / self-ref KEY — ensure the key exists even if value parse missed it.
		if isEnvIdent(entry.Key) && !strings.HasPrefix(entry.Key, "SERVICE_") {
			mergeComposeEnvRefs(dst, []ComposeEnvRef{{Key: entry.Key, Buildtime: buildtime}})
		}
	}
}

func mergeComposeEnvRefs(dst map[string]ComposeEnvRef, refs []ComposeEnvRef) {
	for _, r := range refs {
		if r.Key == "" || strings.HasPrefix(r.Key, "SERVICE_") {
			continue
		}
		if !isEnvIdent(r.Key) {
			continue
		}
		cur, ok := dst[r.Key]
		if !ok {
			dst[r.Key] = r
			continue
		}
		// Prefer a non-empty default / comment if we see a richer ref later.
		if cur.Value == "" && r.Value != "" {
			cur.Value = r.Value
		}
		if cur.Comment == "" && r.Comment != "" {
			cur.Comment = r.Comment
		}
		if r.Buildtime {
			cur.Buildtime = true
		}
		dst[r.Key] = cur
	}
}

// environmentEntries flattens compose environment / args (map or list) to key/value pairs.
func environmentEntries(envAny any) []composeEnvEntry {
	var out []composeEnvEntry
	switch env := envAny.(type) {
	case map[string]any:
		for k, v := range env {
			ks := strings.TrimSpace(k)
			if ks == "" {
				continue
			}
			switch t := v.(type) {
			case nil:
				out = append(out, composeEnvEntry{Key: ks, Value: "${" + ks + "}"})
			case string:
				if strings.TrimSpace(t) == "" {
					out = append(out, composeEnvEntry{Key: ks, Value: "${" + ks + "}"})
				} else {
					out = append(out, composeEnvEntry{Key: ks, Value: t})
				}
			case int, int64, float64, bool:
				continue
			default:
				if s := stringifyYAMLScalar(v); s != "" && strings.Contains(s, "$") {
					out = append(out, composeEnvEntry{Key: ks, Value: s})
				}
			}
		}
	case []any:
		for _, item := range env {
			switch t := item.(type) {
			case string:
				t = strings.TrimSpace(t)
				if t == "" {
					continue
				}
				if i := strings.IndexByte(t, '='); i >= 0 {
					out = append(out, composeEnvEntry{Key: strings.TrimSpace(t[:i]), Value: t[i+1:]})
				} else {
					out = append(out, composeEnvEntry{Key: t, Value: "${" + t + "}"})
				}
			case map[string]any:
				for k, v := range t {
					ks := strings.TrimSpace(k)
					if ks == "" {
						continue
					}
					if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
						out = append(out, composeEnvEntry{Key: ks, Value: s})
					} else {
						out = append(out, composeEnvEntry{Key: ks, Value: "${" + ks + "}"})
					}
				}
			}
		}
	}
	return out
}

func stringifyYAMLScalar(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case bool:
		if t {
			return "true"
		}
		return "false"
	case int:
		return fmt.Sprintf("%d", t)
	case int64:
		return fmt.Sprintf("%d", t)
	case float64:
		return fmt.Sprintf("%v", t)
	default:
		return ""
	}
}

func extractComposeVarRefs(s string) []ComposeEnvRef {
	if s == "" || !strings.Contains(s, "$") {
		return nil
	}
	var out []ComposeEnvRef
	for i := 0; i < len(s); {
		if s[i] != '$' {
			i++
			continue
		}
		// $$ is Compose's escaped literal dollar, not a reference:
		// $$FOO and $${FOO} must not create UI env vars.
		if i+1 < len(s) && s[i+1] == '$' {
			i += 2
			continue
		}
		if i+1 < len(s) && s[i+1] == '{' {
			content, end, ok := extractBalancedBraceContent(s, i+1)
			if !ok {
				i++
				continue
			}
			ref := parseComposeVarContent(content)
			if ref.Key != "" {
				out = append(out, ref)
				if strings.Contains(ref.Value, "${") {
					out = append(out, extractComposeVarRefs(ref.Value)...)
				}
			}
			i = end
			continue
		}
		if i+1 < len(s) && isEnvIdentStart(s[i+1]) {
			j := i + 1
			for j < len(s) && isEnvIdentByte(s[j]) {
				j++
			}
			out = append(out, ComposeEnvRef{Key: s[i+1 : j]})
			i = j
			continue
		}
		i++
	}
	return out
}

// extractBalancedBraceContent expects s[open] == '{'; returns inner content and index after '}'.
func extractBalancedBraceContent(s string, open int) (content string, end int, ok bool) {
	if open >= len(s) || s[open] != '{' {
		return "", open, false
	}
	depth := 0
	for i := open; i < len(s); i++ {
		switch s[i] {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return s[open+1 : i], i + 1, true
			}
		}
	}
	return "", open, false
}

func parseComposeVarContent(content string) ComposeEnvRef {
	content = strings.TrimSpace(content)
	if content == "" {
		return ComposeEnvRef{}
	}
	name, op, def, hasOp := splitComposeVarOperator(content)
	name = strings.TrimSpace(name)
	if name == "" || !isEnvIdent(name) {
		return ComposeEnvRef{}
	}
	ref := ComposeEnvRef{Key: name}
	if !hasOp {
		return ref
	}
	switch op {
	case ":-", "-", ":=", "=":
		ref.Value = def
	case ":?", "?":
		ref.Comment = strings.TrimSpace(def)
		// Required vars get empty value — user must fill (error text is not a secret).
	case ":+", "+":
		// Alternate value used only when the var is set; it is not a
		// default to seed the UI with, but the key still exists.
	}
	return ref
}

// splitComposeVarOperator finds :- / :? / :+ / := / - / ? / + / = at
// brace depth 0 (the operators Docker Compose interpolation supports).
func splitComposeVarOperator(content string) (name, op, def string, ok bool) {
	depth := 0
	for i := 0; i < len(content); i++ {
		c := content[i]
		if c == '{' {
			depth++
			continue
		}
		if c == '}' {
			if depth > 0 {
				depth--
			}
			continue
		}
		if depth != 0 {
			continue
		}
		if i+1 < len(content) && c == ':' && strings.ContainsRune("-?+=", rune(content[i+1])) {
			return content[:i], content[i : i+2], content[i+2:], true
		}
		if strings.ContainsRune("-?+=", rune(c)) {
			return content[:i], content[i : i+1], content[i+1:], true
		}
	}
	return content, "", "", false
}

func envFileKey(k string) bool {
	if k == "" || strings.ContainsAny(k, "\r\n=# \t") {
		return false
	}
	if !isEnvIdentStart(k[0]) {
		return false
	}
	for i := 1; i < len(k); i++ {
		c := k[i]
		if !isEnvIdentByte(c) && c != '.' {
			return false
		}
	}
	return true
}

// ParseEnvFile reads a dotenv file written for Compose. It rejects keys that
// could start another directive and values that still contain a raw newline.
func ParseEnvFile(raw string) (map[string]string, error) {
	out := map[string]string{}
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimRight(line, "\r")
		if strings.ContainsRune(line, '\r') {
			// A raw CR inside a line is a smuggled second assignment
			// for parsers that split on \r; escaped \r is fine.
			return nil, fmt.Errorf("invalid env line")
		}
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok || !envFileKey(key) {
			return nil, fmt.Errorf("invalid env line")
		}
		value = parseEnvValue(value)
		out[key] = value
	}
	return out, nil
}

// parseEnvValue applies dotenv value rules: single-quoted values are
// literal (no $$ collapse, no escapes), double-quoted values unescape and
// collapse $$, unquoted values are trimmed, drop a trailing " #comment",
// and collapse $$. A quoted value may be followed by a comment.
func parseEnvValue(value string) string {
	trimmed := strings.TrimSpace(value)
	if len(trimmed) >= 2 && trimmed[0] == '\'' {
		if end := strings.IndexByte(trimmed[1:], '\''); end >= 0 {
			rest := strings.TrimSpace(trimmed[end+2:])
			if rest == "" || strings.HasPrefix(rest, "#") {
				return trimmed[1 : end+1]
			}
		}
	}
	if len(trimmed) >= 2 && trimmed[0] == '"' {
		// Find the closing quote, honoring backslash escapes.
		for i := 1; i < len(trimmed); i++ {
			if trimmed[i] == '\\' {
				i++
				continue
			}
			if trimmed[i] == '"' {
				rest := strings.TrimSpace(trimmed[i+1:])
				if rest == "" || strings.HasPrefix(rest, "#") {
					return strings.ReplaceAll(unescapeQuotedEnv(trimmed[1:i]), "$$", "$")
				}
				break
			}
		}
	}
	if i := strings.Index(trimmed, " #"); i >= 0 {
		trimmed = strings.TrimSpace(trimmed[:i])
	}
	return strings.ReplaceAll(trimmed, "$$", "$")
}

// unescapeQuotedEnv walks left to right so "\\n" stays a backslash plus n
// and "\n" becomes a newline. A global replace of "\n" before "\\" does the opposite.
func unescapeQuotedEnv(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] != '\\' || i+1 >= len(s) {
			b.WriteByte(s[i])
			continue
		}
		switch s[i+1] {
		case 'n':
			b.WriteByte('\n')
		case 'r':
			b.WriteByte('\r')
		case 't':
			b.WriteByte('\t')
		case '"':
			b.WriteByte('"')
		case '\\':
			b.WriteByte('\\')
		default:
			b.WriteByte(s[i])
			b.WriteByte(s[i+1])
		}
		i++
	}
	return b.String()
}

func isEnvIdent(s string) bool {
	if s == "" || !isEnvIdentStart(s[0]) {
		return false
	}
	for i := 1; i < len(s); i++ {
		if !isEnvIdentByte(s[i]) {
			return false
		}
	}
	return true
}

func isEnvIdentStart(c byte) bool {
	return c == '_' || (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')
}

func isEnvIdentByte(c byte) bool {
	return isEnvIdentStart(c) || (c >= '0' && c <= '9')
}
