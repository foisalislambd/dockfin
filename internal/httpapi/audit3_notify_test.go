package httpapi

import (
	"strings"
	"testing"
)

func TestValidateNotifyServerURL(t *testing.T) {
	for _, bad := range []string{
		"https://user:pass@gotify.example.com",
		"https://gotify.example.com/?token=x",
		"ftp://gotify.example.com",
		"gotify.example.com",
	} {
		if err := validateNotifyServerURL(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	if err := validateNotifyServerURL("https://gotify.example.com/base"); err != nil {
		t.Errorf("rejected valid: %v", err)
	}
}

func TestRedactNotificationConfigServerURL(t *testing.T) {
	out := redactNotificationConfig("gotify", `{"server_url":"https://user:pass@gotify.example.com/?token=x","token":"sekret"}`)
	if strings.Contains(out, "pass") || strings.Contains(out, "token=x") || strings.Contains(out, "sekret") {
		t.Fatalf("secret leaked in redacted config: %s", out)
	}
	if !strings.Contains(out, "gotify.example.com") {
		t.Fatalf("host lost in redaction: %s", out)
	}
}
