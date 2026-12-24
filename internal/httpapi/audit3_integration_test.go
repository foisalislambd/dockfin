package httpapi

import (
	"errors"
	"strings"
	"testing"
)

func TestStripANSIAndSentinelEmptyState(t *testing.T) {
	in := "\x1b[90m2026-12-24T00:00:00Z\x1b[0m \x1b[31mERR\x1b[0m router failed"
	out := stripANSI(in)
	if strings.Contains(out, "\x1b") || !strings.Contains(out, "ERR router failed") {
		t.Fatalf("stripANSI = %q", out)
	}
	resp := containerLogsResponse("", "Error response from daemon: No such container: dockfin-sentinel",
		errors.New("exit status 1"), "Sentinel is not installed on this server yet.")
	if resp["installed"] != false || !strings.Contains(resp["logs"].(string), "not installed") {
		t.Fatalf("resp = %v", resp)
	}
}

func TestClassifyAuditReadable(t *testing.T) {
	_, summary := classifyAudit("POST", "/api/v1/applications/123/domains", "domains", "applications")
	if summary != "Created domain on application" {
		t.Fatalf("summary = %q", summary)
	}
	_, summary = classifyAudit("POST", "/api/v1/applications/123/backups", "backups", "applications")
	if summary != "Created backup on application" {
		t.Fatalf("summary = %q", summary)
	}
}
