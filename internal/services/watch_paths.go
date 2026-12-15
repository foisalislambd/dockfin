package services

import (
	"path"
	"strings"
)

// WatchPathsMatch implements Coolify-style order-based watch path filtering.
// Patterns support *, **, ? and leading ! for negation. Last matching pattern wins,
// evaluated per file: the deploy triggers when any changed file's final
// verdict is a match. Empty patterns → always match. Empty changed files →
// match (insufficient data).
func WatchPathsMatch(patterns string, changedFiles []string) bool {
	patterns = strings.TrimSpace(patterns)
	if patterns == "" {
		return true
	}
	if len(changedFiles) == 0 {
		return true
	}
	type rule struct {
		pattern string
		neg     bool
	}
	var rules []rule
	for _, line := range strings.Split(patterns, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		neg := false
		if strings.HasPrefix(line, "!") {
			neg = true
			line = strings.TrimSpace(strings.TrimPrefix(line, "!"))
		}
		if line == "" {
			continue
		}
		rules = append(rules, rule{pattern: strings.TrimPrefix(line, "./"), neg: neg})
	}
	if len(rules) == 0 {
		return true
	}
	for _, f := range changedFiles {
		f = strings.TrimPrefix(strings.ReplaceAll(f, "\\", "/"), "./")
		matched := false
		for _, r := range rules {
			if watchGlobMatch(r.pattern, f) {
				matched = !r.neg
			}
		}
		if matched {
			return true
		}
	}
	return false
}

// watchGlobMatch matches a slash-separated glob where ** spans zero or
// more path segments and * / ? stay within one segment. A pattern with no
// slash matches the file's base name at any depth.
func watchGlobMatch(pattern, name string) bool {
	pattern = strings.Trim(strings.ReplaceAll(pattern, "\\", "/"), "/")
	name = strings.Trim(strings.ReplaceAll(name, "\\", "/"), "/")
	if pattern == "" || name == "" {
		return false
	}
	if !strings.Contains(pattern, "/") {
		ok, err := path.Match(pattern, path.Base(name))
		return err == nil && ok
	}
	return matchSegments(strings.Split(pattern, "/"), strings.Split(name, "/"))
}

func matchSegments(pattern, name []string) bool {
	for len(pattern) > 0 {
		if pattern[0] == "**" {
			if len(pattern) == 1 {
				return true
			}
			for i := 0; i <= len(name); i++ {
				if matchSegments(pattern[1:], name[i:]) {
					return true
				}
			}
			return false
		}
		if len(name) == 0 {
			return false
		}
		ok, err := path.Match(pattern[0], name[0])
		if err != nil || !ok {
			return false
		}
		pattern, name = pattern[1:], name[1:]
	}
	return len(name) == 0
}
