package envvars

import (
	"regexp"
)

// refPattern matches shared-variable references. Spaces inside the braces
// are allowed, matching the {{vault.KEY}} syntax, and keys may contain
// dots because ValidEnvKey allows dotted environment names.
var refPattern = regexp.MustCompile(`\{\{\s*(team|project|environment|server)\.([A-Za-z_][A-Za-z0-9_.]*)\s*\}\}`)

// Resolve replaces {{team.KEY}} / {{project.KEY}} / {{environment.KEY}} / {{server.KEY}} placeholders.
// Replacement is a single pass: a resolved value that itself contains a
// placeholder is not expanded again, so shared variables cannot chain or
// loop into each other (or into vault references).
func Resolve(value string, scopes map[string]map[string]string) string {
	return refPattern.ReplaceAllStringFunc(value, func(m string) string {
		parts := refPattern.FindStringSubmatch(m)
		if len(parts) != 3 {
			return m
		}
		scope, key := parts[1], parts[2]
		if vals, ok := scopes[scope]; ok {
			if v, ok := vals[key]; ok {
				return v
			}
		}
		return m
	})
}
