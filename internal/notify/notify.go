package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

type Event struct {
	TeamID   string
	Type     string
	Title    string
	Message  string
	Commit   string
	Critical bool
	// AlertRuleID links delivery-history rows to the rule that fired.
	AlertRuleID string
}

type WebhookConfig struct {
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers"`
}

type DiscordConfig struct {
	WebhookURL  string `json:"webhook_url"`
	PingEnabled bool   `json:"ping_enabled"`
}

type SlackConfig struct {
	WebhookURL string `json:"webhook_url"`
}

type TelegramConfig struct {
	BotToken  string            `json:"bot_token"`
	ChatID    string            `json:"chat_id"`
	ThreadIDs map[string]string `json:"thread_ids"`
}

type PushoverConfig struct {
	UserKey  string `json:"user_key"`
	APIToken string `json:"api_token"`
}

type EmailConfig struct {
	UseInstanceEmailSettings bool   `json:"use_instance_email_settings"`
	SMTPFromName             string `json:"smtp_from_name"`
	SMTPFromAddress          string `json:"smtp_from_address"`
	SMTPEnabled              bool   `json:"smtp_enabled"`
	SMTPHost                 string `json:"smtp_host"`
	SMTPPort                 int    `json:"smtp_port"`
	SMTPEncryption           string `json:"smtp_encryption"`
	SMTPUsername             string `json:"smtp_username"`
	SMTPPassword             string `json:"smtp_password"`
	SMTPTimeout              int    `json:"smtp_timeout"`
	ResendEnabled            bool   `json:"resend_enabled"`
	ResendAPIKey             string `json:"resend_api_key"`
	Recipients               string `json:"recipients"` // comma-separated; empty = team members
	IncludeCommitDetails     bool   `json:"include_commit_details"`
}

func EventAllowed(events []string, want string) bool {
	// Empty selection means notify for nothing (test events bypass this in Dispatcher).
	if len(events) == 0 {
		return false
	}
	want = NormalizeEvent(want)
	for _, e := range events {
		if NormalizeEvent(e) == want {
			return true
		}
	}
	return false
}

// NormalizeEvent maps legacy aliases to Coolify-style event keys.
func NormalizeEvent(e string) string {
	switch strings.ToLower(strings.TrimSpace(e)) {
	case "deployment_failed":
		return "deployment_failure"
	case "backup_failed":
		return "backup_failure"
	default:
		return strings.ToLower(strings.TrimSpace(e))
	}
}

func NormalizeEvents(events []string) []string {
	seen := map[string]struct{}{}
	out := make([]string, 0, len(events))
	for _, e := range events {
		n := NormalizeEvent(e)
		if n == "" {
			continue
		}
		if _, ok := seen[n]; ok {
			continue
		}
		seen[n] = struct{}{}
		out = append(out, n)
	}
	return out
}

func IsCritical(eventType string) bool {
	switch strings.ToLower(eventType) {
	case "deployment_failed", "deployment_failure", "backup_failure", "backup_failed",
		"scheduled_task_failure", "docker_cleanup_failure", "server_unreachable",
		"server_disk_usage", "server_patch", "traefik_outdated", "deploy_freeze", "test", "alert_firing":
		return true
	default:
		return false
	}
}

func DefaultEvents() []string {
	return []string{
		"deployment_failure",
		"deploy_freeze",
		"backup_failure",
		"scheduled_task_failure",
		"docker_cleanup_failure",
		"server_disk_usage",
		"server_unreachable",
		"server_patch",
		"traefik_outdated",
		"alert_firing",
	}
}

func SendWebhook(ctx context.Context, cfg WebhookConfig, event Event, policy URLPolicy) error {
	if cfg.URL == "" {
		return fmt.Errorf("webhook url required")
	}
	if err := policy.ValidateHTTPURL(cfg.URL); err != nil {
		return fmt.Errorf("webhook url blocked: %w", err)
	}
	success := event.Type == "test" || !IsCritical(event.Type)
	body, _ := json.Marshal(map[string]any{
		"success": success,
		"type":    event.Type,
		"event":   event.Type,
		"title":   event.Title,
		"message": event.Message,
		"team_id": event.TeamID,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg.URL, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "Dockfin/0.1")
	for k, v := range cfg.Headers {
		if !validWebhookHeader(k, v) {
			return fmt.Errorf("invalid webhook header %q", k)
		}
		req.Header.Set(k, v)
	}
	return doRequest(req, policy)
}

func SendDiscord(ctx context.Context, cfg DiscordConfig, event Event, policy URLPolicy) error {
	if cfg.WebhookURL == "" {
		return fmt.Errorf("discord webhook required")
	}
	if err := policy.ValidateHTTPURL(cfg.WebhookURL); err != nil {
		return fmt.Errorf("discord webhook blocked: %w", err)
	}
	content := fmt.Sprintf("**%s**\n%s", event.Title, event.Message)
	// Resource/rule names ride in Title/Message: without allowed_mentions
	// a name containing @everyone/@here/<@&role> pings the whole server.
	// Only the operator-enabled ping may mention, and only @here.
	mentions := map[string]any{"parse": []string{}}
	if cfg.PingEnabled && (event.Critical || IsCritical(event.Type)) {
		content = "@here\n" + content
		mentions = map[string]any{"parse": []string{"everyone"}}
	}
	body, _ := json.Marshal(map[string]any{"content": content, "allowed_mentions": mentions})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg.WebhookURL, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	return doRequest(req, policy)
}

func SendSlack(ctx context.Context, cfg SlackConfig, event Event, policy URLPolicy) error {
	if cfg.WebhookURL == "" {
		return fmt.Errorf("slack webhook required")
	}
	if err := policy.ValidateHTTPURL(cfg.WebhookURL); err != nil {
		return fmt.Errorf("slack webhook blocked: %w", err)
	}
	// Neutralise Slack broadcast mentions (<!channel>, <!here>,
	// <!everyone>, <@U...>) smuggled in via resource/rule names.
	text := strings.NewReplacer("<!", "< !", "<@", "< @").Replace(
		fmt.Sprintf("*%s*\n%s", event.Title, event.Message))
	body, _ := json.Marshal(map[string]any{"text": text})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg.WebhookURL, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	return doRequest(req, policy)
}

func SendTelegram(ctx context.Context, cfg TelegramConfig, event Event) error {
	if cfg.BotToken == "" || cfg.ChatID == "" {
		return fmt.Errorf("telegram bot_token and chat_id required")
	}
	if !validTelegramToken(cfg.BotToken) {
		// The token is spliced into the API path; anything outside the
		// token alphabet could walk to a different Bot API method.
		return fmt.Errorf("invalid telegram bot_token")
	}
	apiURL := fmt.Sprintf("https://api.telegram.org/bot%s/sendMessage", cfg.BotToken)
	payload := map[string]any{
		"chat_id": cfg.ChatID,
		"text":    fmt.Sprintf("Dockfin: %s\n%s", event.Title, event.Message),
	}
	if cfg.ThreadIDs != nil {
		tid := strings.TrimSpace(cfg.ThreadIDs[event.Type])
		if tid == "" {
			// also try normalized / legacy keys
			tid = strings.TrimSpace(cfg.ThreadIDs[NormalizeEvent(event.Type)])
		}
		if tid != "" {
			var n int
			if _, err := fmt.Sscanf(tid, "%d", &n); err == nil {
				payload["message_thread_id"] = n
			}
		}
	}
	body, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, apiURL, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	return doRequest(req, URLPolicy{})
}

func SendPushover(ctx context.Context, cfg PushoverConfig, event Event) error {
	if cfg.UserKey == "" || cfg.APIToken == "" {
		return fmt.Errorf("pushover user_key and api_token required")
	}
	form := url.Values{}
	form.Set("token", cfg.APIToken)
	form.Set("user", cfg.UserKey)
	form.Set("title", event.Title)
	form.Set("message", event.Message)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.pushover.net/1/messages.json", strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return doRequest(req, URLPolicy{})
}

func validTelegramToken(token string) bool {
	if len(token) < 10 || len(token) > 128 {
		return false
	}
	for _, r := range token {
		ok := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == ':' || r == '_' || r == '-'
		if !ok {
			return false
		}
	}
	return true
}

// validWebhookHeader rejects header names/values that could smuggle a second
// header or a hop-by-hop framing header into the webhook request.
func validWebhookHeader(name, value string) bool {
	if name == "" || len(name) > 128 || len(value) > 8192 {
		return false
	}
	switch http.CanonicalHeaderKey(name) {
	case "Host", "Content-Length", "Transfer-Encoding", "Connection", "Keep-Alive", "Proxy-Authorization", "Proxy-Connection", "Te", "Trailer", "Upgrade":
		return false
	}
	for _, r := range name {
		ok := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' ||
			strings.ContainsRune("!#$%&'*+-.^_`|~", r)
		if !ok {
			return false
		}
	}
	return !strings.ContainsAny(value, "\r\n\x00")
}

func doRequest(req *http.Request, policy URLPolicy) error {
	client := safeHTTPClient(policy)
	resp, err := client.Do(req)
	if err != nil {
		// url.Error embeds the full URL, which for Telegram carries the bot
		// token in its path and for webhooks often carries a secret. Only
		// the host and the underlying cause may reach logs or API replies.
		var urlErr *url.Error
		if errors.As(err, &urlErr) && urlErr.Err != nil {
			return fmt.Errorf("%s: %w", req.URL.Host, urlErr.Err)
		}
		return fmt.Errorf("%s: request failed", req.URL.Host)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 300 {
		return fmt.Errorf("%s status %d", req.URL.Host, resp.StatusCode)
	}
	return nil
}

type GotifyConfig struct {
	ServerURL string `json:"server_url"`
	Token     string `json:"token"` // application token (write-only in API)
	Priority  int    `json:"priority,omitempty"`
}

type NtfyConfig struct {
	ServerURL string `json:"server_url"` // default https://ntfy.sh
	Topic     string `json:"topic"`
	Token     string `json:"token,omitempty"` // access token (write-only in API)
	Username  string `json:"username,omitempty"`
	Password  string `json:"password,omitempty"`
	Priority  string `json:"priority,omitempty"` // min|low|default|high|urgent
}

// SendGotify posts to a Gotify server's /message endpoint. The application
// token travels in the X-Gotify-Key header, never the URL, so it cannot
// leak through request logs or error strings.
func SendGotify(ctx context.Context, cfg GotifyConfig, event Event, policy URLPolicy) error {
	server := strings.TrimRight(strings.TrimSpace(cfg.ServerURL), "/")
	if u, err := url.Parse(server); err != nil || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("gotify server_url must not include credentials, query or fragment")
	}
	if server == "" || strings.TrimSpace(cfg.Token) == "" {
		return fmt.Errorf("gotify server_url and token required")
	}
	if err := policy.ValidateHTTPURL(server); err != nil {
		return fmt.Errorf("gotify server blocked: %w", err)
	}
	priority := cfg.Priority
	if priority <= 0 || priority > 10 {
		priority = 5
		if event.Critical || IsCritical(event.Type) {
			priority = 8
		}
	}
	body, _ := json.Marshal(map[string]any{
		"title":    event.Title,
		"message":  event.Message,
		"priority": priority,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, server+"/message", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Gotify-Key", strings.TrimSpace(cfg.Token))
	return doRequest(req, policy)
}

func validNtfyTopic(topic string) bool {
	if topic == "" || len(topic) > 64 {
		return false
	}
	for _, r := range topic {
		ok := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-'
		if !ok {
			return false
		}
	}
	return true
}

// SendNtfy publishes to an ntfy topic. Title/priority ride in headers per
// the ntfy publishing API; the message is the plain-text body.
func SendNtfy(ctx context.Context, cfg NtfyConfig, event Event, policy URLPolicy) error {
	server := strings.TrimRight(strings.TrimSpace(cfg.ServerURL), "/")
	if server == "" {
		server = "https://ntfy.sh"
	}
	if u, err := url.Parse(server); err != nil || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("ntfy server_url must not include credentials, query or fragment")
	}
	topic := strings.TrimSpace(cfg.Topic)
	if !validNtfyTopic(topic) {
		return fmt.Errorf("ntfy topic required (letters, digits, _ and -)")
	}
	if err := policy.ValidateHTTPURL(server); err != nil {
		return fmt.Errorf("ntfy server blocked: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, server+"/"+topic, strings.NewReader(event.Message))
	if err != nil {
		return err
	}
	// Header values must stay single-line; titles are panel-generated but
	// strip CR/LF defensively.
	title := strings.NewReplacer("\r", " ", "\n", " ").Replace(event.Title)
	req.Header.Set("Title", title)
	priority := strings.ToLower(strings.TrimSpace(cfg.Priority))
	switch priority {
	case "min", "low", "default", "high", "urgent":
	default:
		priority = "default"
		if event.Critical || IsCritical(event.Type) {
			priority = "high"
		}
	}
	req.Header.Set("Priority", priority)
	if tok := strings.TrimSpace(cfg.Token); tok != "" {
		if strings.ContainsAny(tok, "\r\n") {
			return fmt.Errorf("invalid ntfy token")
		}
		req.Header.Set("Authorization", "Bearer "+tok)
	} else if cfg.Username != "" {
		req.SetBasicAuth(cfg.Username, cfg.Password)
	}
	return doRequest(req, policy)
}
