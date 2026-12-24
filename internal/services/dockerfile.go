package services

import (
	"regexp"
	"strconv"
	"strings"
)

var dockerfileEnvLine = regexp.MustCompile(`(?i)^\s*ENV\s+(.+)$`)

// PortFromDockerfile returns the first EXPOSE port of the final
// stage, or 0 if none. A builder stage's EXPOSE (dev server, docs)
// must not become the routed port when the runtime stage exposes
// its own; fall back to any stage only when the final has none.
func PortFromDockerfile(dockerfile string) int {
	stagePort, anyPort := 0, 0
	for _, line := range strings.Split(dockerfile, "\n") {
		trim := strings.TrimSpace(line)
		if len(trim) >= 5 && strings.EqualFold(trim[:5], "FROM ") {
			stagePort = 0
			continue
		}
		if len(trim) < 7 || !strings.EqualFold(trim[:7], "EXPOSE ") {
			continue
		}
		for _, tok := range strings.Fields(trim[7:]) {
			if strings.HasPrefix(tok, "#") {
				break
			}
			// 8080, 8080/tcp, 8000-8010/udp; ${PORT} is not a number.
			if i := strings.IndexByte(tok, '/'); i >= 0 {
				tok = tok[:i]
			}
			if i := strings.IndexByte(tok, '-'); i > 0 {
				tok = tok[:i]
			}
			if n, err := strconv.Atoi(tok); err == nil && n > 0 && n <= 65535 {
				if anyPort == 0 {
					anyPort = n
				}
				if stagePort == 0 {
					stagePort = n
				}
				break
			}
		}
	}
	if stagePort != 0 {
		return stagePort
	}
	return anyPort
}

// EnvFromDockerfile extracts KEY=value pairs from ENV instructions.
// Supports both `ENV KEY=value` and `ENV KEY value` forms; skips empty keys.
func EnvFromDockerfile(dockerfile string) map[string]string {
	out := map[string]string{}
	for _, raw := range strings.Split(dockerfile, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		m := dockerfileEnvLine.FindStringSubmatch(line)
		if len(m) < 2 {
			continue
		}
		rest := strings.TrimSpace(m[1])
		// Multi-var: ENV A=1 B=2
		if strings.Contains(rest, "=") {
			for _, part := range splitDockerfileEnvParts(rest) {
				k, v, ok := strings.Cut(part, "=")
				k = strings.TrimSpace(k)
				if !ok || !isEnvIdent(k) {
					continue
				}
				out[k] = unquoteDockerfileValue(strings.TrimSpace(v))
			}
			continue
		}
		// ENV KEY value
		fields := strings.Fields(rest)
		if len(fields) >= 2 && isEnvIdent(fields[0]) {
			out[fields[0]] = unquoteDockerfileValue(strings.Join(fields[1:], " "))
		}
	}
	return out
}

func splitDockerfileEnvParts(s string) []string {
	var parts []string
	var b strings.Builder
	inQuote := byte(0)
	for i := 0; i < len(s); i++ {
		c := s[i]
		if inQuote != 0 {
			b.WriteByte(c)
			if c == inQuote {
				// An even run of backslashes does not escape the quote.
				slashes := 0
				for j := i - 1; j >= 0 && s[j] == '\\'; j-- {
					slashes++
				}
				if slashes%2 == 0 {
					inQuote = 0
				}
			}
			continue
		}
		if c == '"' || c == '\'' {
			inQuote = c
			b.WriteByte(c)
			continue
		}
		if c == ' ' || c == '\t' {
			if b.Len() > 0 {
				parts = append(parts, b.String())
				b.Reset()
			}
			continue
		}
		b.WriteByte(c)
	}
	if b.Len() > 0 {
		parts = append(parts, b.String())
	}
	return parts
}

func unquoteDockerfileValue(v string) string {
	if len(v) >= 2 {
		if (v[0] == '"' && v[len(v)-1] == '"') || (v[0] == '\'' && v[len(v)-1] == '\'') {
			return v[1 : len(v)-1]
		}
	}
	return v
}

// InjectDockerfileBuildArgs inserts missing `ARG KEY` lines after
// every FROM so `docker build --build-arg KEY=…` can consume Dockfin
// build-time env vars in each stage (Coolify-style). A global ARG
// before the first FROM is not visible inside a stage unless
// redeclared, and the final stage is where runtime config is usually
// baked in — first-stage-only injection silently dropped the values
// there. Existing per-stage declarations are left untouched.
func InjectDockerfileBuildArgs(dockerfile string, keys []string) string {
	if strings.TrimSpace(dockerfile) == "" || len(keys) == 0 {
		return dockerfile
	}
	var want []string
	seen := map[string]struct{}{}
	for _, k := range keys {
		k = strings.TrimSpace(k)
		// A key is spliced into a Dockerfile line; anything but a plain
		// identifier (newline, dot, dash) could inject instructions.
		if !isEnvIdent(k) {
			continue
		}
		if _, ok := seen[k]; ok {
			continue
		}
		seen[k] = struct{}{}
		want = append(want, k)
	}
	if len(want) == 0 {
		return dockerfile
	}
	lines := strings.Split(dockerfile, "\n")
	// Declared ARG names per stage (stage 0 = before first FROM).
	declared := []map[string]struct{}{{}}
	for _, raw := range lines {
		line := strings.TrimSpace(raw)
		if len(line) >= 5 && strings.EqualFold(line[:5], "FROM ") {
			declared = append(declared, map[string]struct{}{})
			continue
		}
		if len(line) < 4 || !strings.EqualFold(line[:4], "ARG ") {
			continue
		}
		rest := strings.TrimSpace(line[4:])
		k, _, _ := strings.Cut(rest, "=")
		if k = strings.TrimSpace(k); k != "" {
			declared[len(declared)-1][k] = struct{}{}
		}
	}
	out := make([]string, 0, len(lines)+len(want)*2)
	stage := 0
	inserted := false
	for _, line := range lines {
		out = append(out, line)
		trim := strings.TrimSpace(line)
		if len(trim) >= 5 && strings.EqualFold(trim[:5], "FROM ") {
			stage++
			for _, k := range want {
				if _, ok := declared[stage][k]; !ok {
					out = append(out, "ARG "+k)
					inserted = true
				}
			}
		}
	}
	if !inserted {
		// No FROM at all: prepend so the args at least parse.
		pre := make([]string, 0, len(want))
		for _, k := range want {
			if _, ok := declared[0][k]; !ok {
				pre = append(pre, "ARG "+k)
			}
		}
		out = append(pre, out...)
	}
	return strings.Join(out, "\n")
}
