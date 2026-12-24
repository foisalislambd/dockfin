package notify

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func captureBody(t *testing.T, send func(url string) error) map[string]any {
	t.Helper()
	var body []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	if err := send(srv.URL); err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("body not json: %s", body)
	}
	return out
}

// A resource/rule name containing @everyone must not ping the server.
func TestDiscordMentionInjectionBlocked(t *testing.T) {
	ev := Event{Type: "alert_firing", Title: "Alert @everyone", Message: "<@&123> hi", Critical: true}
	out := captureBody(t, func(url string) error {
		return SendDiscord(context.Background(), DiscordConfig{WebhookURL: url}, ev, URLPolicy{AllowLocalhost: true})
	})
	mentions, _ := out["allowed_mentions"].(map[string]any)
	parse, _ := mentions["parse"].([]any)
	if len(parse) != 0 {
		t.Fatalf("allowed_mentions parse = %v, want empty", parse)
	}
	// Operator-enabled ping still works.
	out = captureBody(t, func(url string) error {
		return SendDiscord(context.Background(), DiscordConfig{WebhookURL: url, PingEnabled: true}, ev, URLPolicy{AllowLocalhost: true})
	})
	if !strings.HasPrefix(out["content"].(string), "@here") {
		t.Fatalf("ping content = %v", out["content"])
	}
}

func TestSlackMentionInjectionEscaped(t *testing.T) {
	ev := Event{Type: "alert_firing", Title: "Alert <!channel>", Message: "<@U123> hi"}
	out := captureBody(t, func(url string) error {
		return SendSlack(context.Background(), SlackConfig{WebhookURL: url}, ev, URLPolicy{AllowLocalhost: true})
	})
	text := out["text"].(string)
	if strings.Contains(text, "<!channel>") || strings.Contains(text, "<@U123>") {
		t.Fatalf("slack mention not escaped: %s", text)
	}
}
