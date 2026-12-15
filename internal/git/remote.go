package git

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/dockfin/dockfin/internal/netsafe"
)

// ValidateRemote accepts http(s), ssh, git, and scp-style git@host:path URLs.
// It rejects option injection, local filesystem paths, ext:: helpers, and
// cloud metadata hosts. Those URLs are passed to git on the control plane
// during compose detection, where a hostile remote would execute as the API.
func ValidateRemote(raw string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.ContainsAny(raw, " \t\r\n'\\") {
		return fmt.Errorf("invalid git repository")
	}
	if strings.HasPrefix(raw, "-") || strings.Contains(raw, "..") || strings.ContainsAny(raw, ";|&$`(){}<>") ||
		strings.Contains(strings.ToLower(raw), "%00") || strings.Contains(strings.ToLower(raw), "%0a") ||
		strings.Contains(strings.ToLower(raw), "%0d") {
		return fmt.Errorf("invalid git repository")
	}
	lower := strings.ToLower(raw)
	switch {
	case strings.HasPrefix(lower, "https://"), strings.HasPrefix(lower, "http://"),
		strings.HasPrefix(lower, "ssh://"), strings.HasPrefix(lower, "git://"):
		u, err := url.Parse(raw)
		if err != nil || u.Hostname() == "" || u.RawQuery != "" || u.Fragment != "" {
			return fmt.Errorf("invalid git repository")
		}
		// A host or user starting with '-' is handed to ssh/curl as an
		// option (ssh://-oProxyCommand=... is the classic form).
		if strings.HasPrefix(u.Hostname(), "-") || strings.Contains(u.Hostname(), "%") {
			return fmt.Errorf("invalid git repository")
		}
		if port := u.Port(); port != "" {
			if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
				return fmt.Errorf("invalid git repository")
			}
		}
		if u.User != nil {
			user := u.User.Username()
			if user == "" || strings.HasPrefix(user, "-") || strings.ContainsAny(user, " \t\r\n@") {
				return fmt.Errorf("invalid git repository")
			}
			if strings.HasPrefix(lower, "ssh://") && !ValidSSHUser(user) {
				return fmt.Errorf("invalid git repository")
			}
		}
		if BlockedFetchHost(u.Hostname()) {
			return fmt.Errorf("git host is not allowed")
		}
		return nil
	case strings.HasPrefix(raw, "git@"):
		rest := strings.TrimPrefix(raw, "git@")
		host, path, ok := strings.Cut(rest, ":")
		if strings.HasPrefix(rest, "[") {
			// git@[fd00:ec2::254]:path — the first colon is inside the
			// IPv6 literal, not the host/path separator.
			if end := strings.Index(rest, "]:"); end >= 0 {
				host, path, ok = rest[1:end], rest[end+2:], true
			} else {
				ok = false
			}
		}
		// A second '@' would move the real host (git@github.com@evil:path
		// is user git@github.com on host evil); a leading '-' is an ssh option.
		if !ok || host == "" || path == "" || strings.HasPrefix(path, "-") ||
			strings.HasPrefix(host, "-") || strings.ContainsAny(host, "@/\\%") || strings.Contains(path, "%") {
			return fmt.Errorf("invalid git repository")
		}
		if BlockedFetchHost(host) {
			return fmt.Errorf("git host is not allowed")
		}
		return nil
	default:
		// owner/name shorthand. Anything else is a local path or a git helper.
		if strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, ".") || strings.Count(raw, "/") != 1 {
			return fmt.Errorf("invalid git repository")
		}
		owner, name, _ := strings.Cut(raw, "/")
		if owner == "" || name == "" || strings.Contains(name, "/") || strings.Contains(raw, ":") {
			return fmt.Errorf("invalid git repository")
		}
		if ip := netsafe.ParseIPLoose(owner); ip != nil {
			return fmt.Errorf("invalid git repository")
		}
		if strings.Contains(strings.ToLower(owner), "169.254.169.254") || strings.Contains(strings.ToLower(name), "169.254.169.254") {
			return fmt.Errorf("invalid git repository")
		}
		if !gitShorthandPart(owner) || !gitShorthandPart(name) {
			return fmt.Errorf("invalid git repository")
		}
		return nil
	}
}

// ValidateRef rejects branch and commit values git would treat as options or
// as refspec/revision syntax (a ':' would turn a fetch into a ref update).
func ValidateRef(ref string) error {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return nil
	}
	if strings.HasPrefix(ref, "-") || strings.Contains(ref, "..") ||
		strings.ContainsAny(ref, " \t\r\n'\"\\~^:?*[") ||
		strings.Contains(ref, "@{") || strings.Contains(ref, "//") ||
		ref == "@" || strings.HasPrefix(ref, "/") || strings.HasSuffix(ref, "/") ||
		strings.HasSuffix(ref, ".") || strings.HasSuffix(ref, ".lock") {
		return fmt.Errorf("invalid git ref")
	}
	for _, r := range ref {
		if r < 0x20 || r == 0x7f {
			return fmt.Errorf("invalid git ref")
		}
	}
	for _, part := range strings.Split(ref, "/") {
		if strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".lock") {
			return fmt.Errorf("invalid git ref")
		}
	}
	return nil
}

// gitShorthandPart is a GitHub-style owner or repository name.
// A letter is required so numeric hosts and metadata addresses cannot hide in owner/name form.
func gitShorthandPart(s string) bool {
	if s == "" || len(s) > 128 {
		return false
	}
	letter := false
	for _, r := range s {
		switch {
		case r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z':
			letter = true
		case r >= '0' && r <= '9' || r == '.' || r == '_' || r == '-':
		default:
			return false
		}
	}
	return letter
}

// ValidSSHUser is the remote user placed in a git SSH URL.
func ValidSSHUser(user string) bool {
	if user == "" {
		return false
	}
	if len(user) > 32 {
		return false
	}
	for _, r := range user {
		ok := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '_' || r == '-'
		if !ok {
			return false
		}
	}
	return true
}

// BlockedFetchHost reports cloud metadata names and addresses that must never
// be fetched, in any literal form (2852039166, 0xa9fea9fe, 0251.0376.0251.0376,
// [fd00:ec2::254], metadata.google.internal. with a root dot). Private and
// loopback hosts stay allowed: a self-hosted git server is a normal target.
func BlockedFetchHost(host string) bool {
	h := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	h = strings.Trim(h, "[]")
	if h == "" || strings.Contains(h, "%") {
		return true // zone ids and encoded hosts are never a fetch target
	}
	if netsafe.BlockedMetadataHost(h) {
		return true
	}
	if ip := netsafe.ParseIPLoose(h); ip != nil {
		return netsafe.AlwaysBlockedIP(ip)
	}
	// A numeric form too large to be an address must not fall through as a
	// hostname some resolver reads differently.
	return netsafe.LooksLikeIP(h)
}
