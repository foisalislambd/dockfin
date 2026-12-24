package redact

import (
	"regexp"
	"strings"
)

var (
	// scheme://user:pass@host for any scheme (https, postgres, redis, amqp, ...)
	urlUserInfo = regexp.MustCompile(`(?i)([a-z][a-z0-9+.-]*://)([^/@\s:]+):([^@/\s]+)@`)
	// scheme://token@host (no password part) — the userinfo itself is the secret.
	// Only for http(s)/git/ssh style URLs where a bare token is common; a plain
	// username in e.g. postgres://dockfin@host is not a secret.
	urlTokenOnly = regexp.MustCompile(`(?i)(https?://|git://|ssh://)([^/@\s:]{16,})@`)
	xAccessTok   = regexp.MustCompile(`(?i)x-access-token:[^@\s/]+@`)
	oauth2Tok    = regexp.MustCompile(`(?i)oauth2:[^@\s/]+@`)
	ghTokens     = regexp.MustCompile(`(?i)\b(gh[pousr]_[A-Za-z0-9_]{20,}|github_pat_[A-Za-z0-9_]{20,})\b`)
	// Authorization: Bearer/Basic/Token <value>, and bare "Bearer <value>".
	authHdr = regexp.MustCompile(`(?i)(authorization:\s*(?:bearer|basic|token)\s+)(\S+)`)
	bearer  = regexp.MustCompile(`(?i)(\bbearer\s+)([A-Za-z0-9._~+/=-]{12,})`)
	// key=value / key: value secrets in env dumps, DSNs and query strings.
	kvSecret = regexp.MustCompile(`(?im)(^|[\s?&;{,"'])([a-z0-9_-]*?(?:password|passwd|pwd|secret|token|api[_-]?key|master[_-]?key|access[_-]?key|private[_-]?key|client[_-]?secret|credential)|auth)s?(\s*[:=]\s*)("[^"]*"|'[^']*'|[^\s&,;"']+)`)
	// Well-known token shapes.
	awsKey    = regexp.MustCompile(`\b(AKIA|ASIA)[0-9A-Z]{16}\b`)
	slackTok  = regexp.MustCompile(`\bxox[baprs]-[A-Za-z0-9-]{10,}\b`)
	stripeKey = regexp.MustCompile(`\b[rs]k_(live|test)_[A-Za-z0-9]{16,}\b`)
	openAIKey = regexp.MustCompile(`\bsk-(ant-)?[A-Za-z0-9_-]{20,}\b`)
	jwt       = regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\b`)
	privKey   = regexp.MustCompile(`(?s)-----BEGIN [A-Z ]*PRIVATE KEY-----.*?-----END [A-Z ]*PRIVATE KEY-----`)
	cookieHdr = regexp.MustCompile(`(?i)((?:set-)?cookie:\s*)(\S.*)`)
	// Dockfin's own credentials: MCP tokens and REST API tokens.
	dockfinTok = regexp.MustCompile(`\bdf(?:mcp|in)_[A-Za-z0-9_-]{16,}\b`)
)

// Secrets strips credentials commonly leaked in git/HTTP error text and logs.
func Secrets(s string) string {
	if s == "" {
		return s
	}
	out := privKey.ReplaceAllString(s, "***")
	out = xAccessTok.ReplaceAllString(out, "x-access-token:***@")
	out = oauth2Tok.ReplaceAllString(out, "oauth2:***@")
	out = urlUserInfo.ReplaceAllString(out, `${1}${2}:***@`)
	out = urlTokenOnly.ReplaceAllString(out, `${1}***@`)
	out = ghTokens.ReplaceAllString(out, "***")
	out = authHdr.ReplaceAllString(out, `${1}***`)
	out = bearer.ReplaceAllString(out, `${1}***`)
	out = cookieHdr.ReplaceAllString(out, `${1}***`)
	out = kvSecret.ReplaceAllString(out, `${1}${2}${3}***`)
	out = awsKey.ReplaceAllString(out, "***")
	out = slackTok.ReplaceAllString(out, "***")
	out = stripeKey.ReplaceAllString(out, "***")
	out = openAIKey.ReplaceAllString(out, "***")
	out = jwt.ReplaceAllString(out, "***")
	out = dockfinTok.ReplaceAllString(out, "***")
	return out
}

// Error returns err.Error() with secrets redacted. Nil-safe.
func Error(err error) string {
	if err == nil {
		return ""
	}
	return Secrets(err.Error())
}

// Join redacts a multi-part message.
func Join(parts ...string) string {
	return Secrets(strings.Join(parts, " "))
}
