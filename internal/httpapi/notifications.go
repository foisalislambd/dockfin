package httpapi

import (
	"encoding/json"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/dockfin/dockfin/internal/notify"
	"github.com/dockfin/dockfin/internal/store"
	"github.com/go-chi/chi/v5"
)

var notificationChannels = []string{"email", "discord", "telegram", "slack", "pushover", "webhook", "gotify", "ntfy"}

type notificationDTO struct {
	ID      string          `json:"id,omitempty"`
	Channel string          `json:"channel"`
	Enabled bool            `json:"enabled"`
	Events  []string        `json:"events"`
	Config  json.RawMessage `json:"config"`
	// SecretsConfigured names secret fields that hold a saved value
	// (names only, never values) so the UI can say "saved — leave
	// blank to keep" instead of showing a mysteriously blank field.
	SecretsConfigured []string `json:"secrets_configured,omitempty"`
}

func (a *API) handleListNotifications(w http.ResponseWriter, r *http.Request) {
	// Notification configs hold webhook URLs, recipients and SMTP
	// identities; team admin only.
	if !requireTeamAdmin(w, r) {
		return
	}
	// Configs carry destinations/identities even with secrets blanked.
	w.Header().Set("Cache-Control", "no-store")
	teamID := currentTeamID(r)
	existing, err := a.Store.ListNotificationSettings(r.Context(), teamID)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	byCh := map[string]store.NotificationSetting{}
	for _, n := range existing {
		byCh[n.Channel] = n
	}
	out := make([]notificationDTO, 0, len(notificationChannels))
	for _, ch := range notificationChannels {
		dto := notificationDTO{
			Channel: ch,
			Enabled: false,
			Events:  notify.DefaultEvents(),
			Config:  json.RawMessage(defaultNotificationConfig(ch)),
		}
		if n, ok := byCh[ch]; ok {
			dto.ID = n.ID.String()
			dto.Enabled = n.Enabled
			dto.Events = notify.NormalizeEvents(n.Events)
			cfg := defaultNotificationConfig(ch)
			if n.ConfigEnc != "" {
				if plain, err := a.Store.Box.DecryptString(n.ConfigEnc); err == nil && plain != "" {
					cfg = plain
				}
			}
			dto.Config = json.RawMessage(redactNotificationConfig(ch, cfg))
			dto.SecretsConfigured = notificationSecretsConfigured(ch, cfg)
		}
		out = append(out, dto)
	}
	writeJSON(w, http.StatusOK, map[string]any{"notifications": out})
}

func (a *API) handleUpsertNotification(w http.ResponseWriter, r *http.Request) {
	if !requireTeamAdmin(w, r) {
		return
	}
	channel := strings.ToLower(chi.URLParam(r, "channel"))
	if !validNotificationChannel(channel) {
		writeError(w, http.StatusBadRequest, "invalid channel")
		return
	}
	var body struct {
		Enabled bool            `json:"enabled"`
		Config  json.RawMessage `json:"config"`
		Events  *[]string       `json:"events"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	var events []string
	if body.Events == nil {
		events = notify.DefaultEvents()
	} else {
		events = notify.NormalizeEvents(*body.Events)
	}
	cfgBytes := body.Config
	if len(cfgBytes) == 0 {
		cfgBytes = json.RawMessage(defaultNotificationConfig(channel))
	}
	// The config must be a JSON object: anything else (array, string,
	// number) would be stored verbatim and echoed back by the list
	// endpoint's redaction, which only understands objects.
	var cfgObj map[string]any
	if json.Unmarshal(cfgBytes, &cfgObj) != nil || cfgObj == nil {
		writeError(w, http.StatusBadRequest, "config must be a JSON object")
		return
	}
	if len(cfgBytes) > 32<<10 {
		writeError(w, http.StatusBadRequest, "config is too large")
		return
	}
	// Only known keys are stored: an arbitrary key (e.g. a secret under a
	// name redaction does not know) would otherwise be echoed back by the
	// list endpoint verbatim. Reject rather than silently drop, so an API
	// client using a wrong key name (e.g. gotify "server" for
	// "server_url") learns instead of believing it saved.
	if unknown := unknownNotificationConfigKeys(channel, cfgObj); len(unknown) > 0 {
		writeError(w, http.StatusBadRequest, "unknown config keys for "+channel+": "+strings.Join(unknown, ", "))
		return
	}
	cfgBytes = filterNotificationConfig(channel, cfgObj)

	// Merge secrets: empty password fields keep previous values.
	cfgBytes = a.mergeNotificationSecrets(r, channel, cfgBytes)

	if body.Enabled {
		if err := validateNotificationConfig(channel, cfgBytes); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
	}

	enc, err := a.Store.Box.EncryptString(string(cfgBytes))
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	n, err := a.Store.UpsertNotificationSetting(r.Context(), currentTeamID(r), channel, body.Enabled, enc, events)
	if err != nil {
		mapStoreErr(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "ok",
		"notification": notificationDTO{
			ID:                n.ID.String(),
			Channel:           n.Channel,
			Enabled:           n.Enabled,
			Events:            notify.NormalizeEvents(n.Events),
			Config:            json.RawMessage(redactNotificationConfig(channel, string(cfgBytes))),
			SecretsConfigured: notificationSecretsConfigured(channel, string(cfgBytes)),
		},
	})
}

func (a *API) handleTestNotification(w http.ResponseWriter, r *http.Request) {
	if !requireTeamAdmin(w, r) {
		return
	}
	channel := strings.ToLower(chi.URLParam(r, "channel"))
	if !validNotificationChannel(channel) {
		writeError(w, http.StatusBadRequest, "invalid channel")
		return
	}
	// A test send is an outbound request/mail to a configured (or, for
	// email, caller-chosen) destination: cap it per team+channel so it
	// cannot be used as a spam/SSRF amplifier.
	if ok, retry := a.requestLimiter().allow(
		"notify-test:"+currentTeamID(r).String()+":"+channel, 10, time.Minute); !ok {
		writeRateLimited(w, retry)
		return
	}
	var body struct {
		Email string `json:"email"`
	}
	if err := decodeJSONOptional(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}

	teamID := currentTeamID(r)
	n, err := a.Store.GetNotificationSetting(r.Context(), teamID, channel)
	if err != nil {
		writeError(w, http.StatusBadRequest, "save and enable this channel before sending a test")
		return
	}
	if !n.Enabled {
		writeError(w, http.StatusBadRequest, "channel is disabled")
		return
	}
	cfgJSON, err := a.Store.Box.DecryptString(n.ConfigEnc)
	if err != nil || cfgJSON == "" {
		cfgJSON = "{}"
	}
	if channel == "email" && strings.TrimSpace(body.Email) != "" {
		// Single bare address only (same rule as the MCP test tool):
		// the override must not turn the panel SMTP identity into a
		// multi-recipient mail relay.
		if !validEmailAddress(strings.TrimSpace(body.Email)) {
			writeError(w, http.StatusBadRequest, "email must be a single valid address")
			return
		}
		var cfg notify.EmailConfig
		_ = json.Unmarshal([]byte(cfgJSON), &cfg)
		cfg.Recipients = strings.TrimSpace(body.Email)
		b, _ := json.Marshal(cfg)
		cfgJSON = string(b)
	}

	ev := notify.Event{
		Type:     "test",
		Title:    "Test Notification",
		Message:  "If you are seeing this, it means that your " + channel + " settings are correct.",
		Critical: true,
	}
	disp := &notify.Dispatcher{Store: a.Store}
	if err := disp.SendChannel(r.Context(), teamID, channel, cfgJSON, ev); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "sent"})
}

func (a *API) mergeNotificationSecrets(r *http.Request, channel string, incoming json.RawMessage) json.RawMessage {
	prev, err := a.Store.GetNotificationSetting(r.Context(), currentTeamID(r), channel)
	if err != nil || prev.ConfigEnc == "" {
		return incoming
	}
	prevPlain, err := a.Store.Box.DecryptString(prev.ConfigEnc)
	if err != nil || prevPlain == "" {
		return incoming
	}
	var prevMap, nextMap map[string]any
	if json.Unmarshal([]byte(prevPlain), &prevMap) != nil {
		return incoming
	}
	if json.Unmarshal(incoming, &nextMap) != nil {
		return incoming
	}
	for _, k := range notificationSecretKeys(channel) {
		raw, present := nextMap[k]
		v, isStr := raw.(string)
		// Blank, masked, or omitted entirely (partial API update) all
		// mean "keep the stored secret" — never wipe it by accident.
		if !present || (isStr && (v == "" || v == "********")) {
			if old, ok := prevMap[k]; ok {
				nextMap[k] = old
			}
		}
	}
	if channel == "webhook" {
		if h, ok := nextMap["headers"].(map[string]any); !ok || len(h) == 0 {
			if old, ok := prevMap["headers"]; ok {
				nextMap["headers"] = old
			}
		}
	}
	out, err := json.Marshal(nextMap)
	if err != nil {
		return incoming
	}
	return out
}

func validNotificationChannel(ch string) bool {
	for _, c := range notificationChannels {
		if c == ch {
			return true
		}
	}
	return false
}

// serverURLKeys may embed credentials in userinfo/query; they are shown
// to team admins only, but must not round-trip secrets to the browser.
func redactServerURLs(m map[string]any) {
	for _, k := range []string{"server_url"} {
		v, ok := m[k].(string)
		if !ok || v == "" {
			continue
		}
		if i := strings.Index(v, "://"); i >= 0 {
			rest := v[i+3:]
			if j := strings.Index(rest, "@"); j >= 0 {
				rest = rest[j+1:]
				v = v[:i+3] + rest
			}
		}
		if j := strings.IndexAny(v, "?#"); j >= 0 {
			v = v[:j]
		}
		m[k] = v
	}
}

func notificationSecretKeys(channel string) []string {
	keys := []string{"smtp_password", "resend_api_key", "bot_token", "api_token", "user_key", "token", "password"}
	// webhook_url is password-masked in the UI for Discord/Slack; keep previous if blanked.
	if channel == "discord" || channel == "slack" {
		keys = append(keys, "webhook_url")
	}
	// Generic webhook URL frequently embeds a token; treat as secret.
	if channel == "webhook" {
		keys = append(keys, "url")
	}
	return keys
}

// redactNotificationConfig blanks secret fields so the browser never stores plaintext secrets.
// Empty values on save are merged back from the previous encrypted config.
func redactNotificationConfig(channel, cfgJSON string) string {
	var m map[string]any
	if json.Unmarshal([]byte(cfgJSON), &m) != nil || m == nil {
		// Legacy/corrupt non-object config: never echo it verbatim.
		return defaultNotificationConfig(channel)
	}
	// Drop unknown keys too: a secret stored under a name redaction
	// does not know must not be echoed (pre-allowlist rows).
	allowed := notificationConfigKeys(channel)
	for k := range m {
		if !allowed[k] {
			delete(m, k)
		}
	}
	for _, k := range notificationSecretKeys(channel) {
		if v, ok := m[k].(string); ok && v != "" {
			m[k] = ""
		}
	}
	if channel == "gotify" || channel == "ntfy" {
		redactServerURLs(m)
	}
	if channel == "webhook" {
		// Headers commonly carry Authorization tokens.
		if _, ok := m["headers"]; ok {
			m["headers"] = map[string]any{}
		}
	}
	out, err := json.Marshal(m)
	if err != nil {
		return cfgJSON
	}
	return string(out)
}

func defaultNotificationConfig(channel string) string {
	switch channel {
	case "email":
		return `{"use_instance_email_settings":true,"smtp_from_name":"","smtp_from_address":"","smtp_enabled":false,"smtp_host":"","smtp_port":587,"smtp_encryption":"starttls","smtp_username":"","smtp_password":"","smtp_timeout":30,"resend_enabled":false,"resend_api_key":"","recipients":""}`
	case "discord":
		return `{"webhook_url":"","ping_enabled":false}`
	case "telegram":
		return `{"bot_token":"","chat_id":"","thread_ids":{}}`
	case "slack":
		return `{"webhook_url":""}`
	case "pushover":
		return `{"user_key":"","api_token":""}`
	case "webhook":
		return `{"url":"","headers":{}}`
	case "gotify":
		return `{"server_url":"","token":"","priority":0}`
	case "ntfy":
		return `{"server_url":"https://ntfy.sh","topic":"","token":"","username":"","password":"","priority":""}`
	default:
		return `{}`
	}
}

// notificationConfigKeys is the per-channel allowlist of stored keys.
func notificationConfigKeys(channel string) map[string]bool {
	var def map[string]any
	_ = json.Unmarshal([]byte(defaultNotificationConfig(channel)), &def)
	keys := make(map[string]bool, len(def)+2)
	for k := range def {
		keys[k] = true
	}
	// Keys the UI/API legitimately send that defaults omit.
	switch channel {
	case "email":
		keys["include_commit_details"] = true
	case "telegram":
		keys["thread_ids"] = true
	}
	return keys
}

func unknownNotificationConfigKeys(channel string, cfg map[string]any) []string {
	allowed := notificationConfigKeys(channel)
	var out []string
	for k := range cfg {
		if !allowed[k] {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// notificationSecretsConfigured lists secret field names holding a
// non-empty saved value (names only).
func notificationSecretsConfigured(channel, cfgJSON string) []string {
	var m map[string]any
	if json.Unmarshal([]byte(cfgJSON), &m) != nil {
		return nil
	}
	var out []string
	for _, k := range notificationSecretKeys(channel) {
		if v, ok := m[k].(string); ok && strings.TrimSpace(v) != "" {
			out = append(out, k)
		}
	}
	if channel == "webhook" {
		if h, ok := m["headers"].(map[string]any); ok && len(h) > 0 {
			out = append(out, "headers")
		}
	}
	return out
}

func filterNotificationConfig(channel string, cfg map[string]any) json.RawMessage {
	allowed := notificationConfigKeys(channel)
	out := make(map[string]any, len(cfg))
	for k, v := range cfg {
		if allowed[k] {
			out[k] = v
		}
	}
	raw, err := json.Marshal(out)
	if err != nil {
		return json.RawMessage(defaultNotificationConfig(channel))
	}
	return raw
}

// validNotifyURL checks a destination URL shape at save time (scheme/host,
// and no userinfo/query/fragment for server-base URLs where the sender
// appends a path). SSRF egress policy still applies at send time.
func validNotifyURL(raw string, base bool) bool {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.ContainsAny(raw, " \t\r\n\\") {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return false
	}
	if base && (u.User != nil || u.RawQuery != "" || u.Fragment != "") {
		return false
	}
	if port := u.Port(); port != "" {
		if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
			return false
		}
	}
	return true
}

func validateNotificationConfig(channel string, cfg json.RawMessage) error {
	switch channel {
	case "discord":
		var c notify.DiscordConfig
		_ = json.Unmarshal(cfg, &c)
		if !validNotifyURL(c.WebhookURL, false) {
			return errStr("Discord Webhook URL must be an http(s) URL.")
		}
	case "slack":
		var c notify.SlackConfig
		_ = json.Unmarshal(cfg, &c)
		if !validNotifyURL(c.WebhookURL, false) {
			return errStr("Slack Webhook URL must be an http(s) URL.")
		}
	case "telegram":
		var c notify.TelegramConfig
		_ = json.Unmarshal(cfg, &c)
		if strings.TrimSpace(c.BotToken) == "" || strings.TrimSpace(c.ChatID) == "" {
			return errStr("Telegram bot token and chat ID are required.")
		}
	case "pushover":
		var c notify.PushoverConfig
		_ = json.Unmarshal(cfg, &c)
		if strings.TrimSpace(c.UserKey) == "" || strings.TrimSpace(c.APIToken) == "" {
			return errStr("Pushover user key and API token are required.")
		}
	case "webhook":
		var c notify.WebhookConfig
		_ = json.Unmarshal(cfg, &c)
		if !validNotifyURL(c.URL, false) {
			return errStr("Webhook URL must be an http(s) URL.")
		}
		if len(c.Headers) > 32 {
			return errStr("Too many webhook headers (max 32).")
		}
	case "gotify":
		var c notify.GotifyConfig
		_ = json.Unmarshal(cfg, &c)
		if strings.TrimSpace(c.ServerURL) == "" || strings.TrimSpace(c.Token) == "" {
			return errStr("Gotify server URL and application token are required.")
		}
		if !validNotifyURL(c.ServerURL, true) {
			return errStr("Gotify server URL must be an http(s) URL without credentials, query or fragment.")
		}
		if c.Priority < 0 || c.Priority > 10 {
			return errStr("Gotify priority must be between 0 and 10.")
		}
		if err := validateNotifyServerURL(c.ServerURL); err != nil {
			return err
		}
	case "ntfy":
		var c notify.NtfyConfig
		_ = json.Unmarshal(cfg, &c)
		if strings.TrimSpace(c.Topic) == "" {
			return errStr("ntfy topic is required.")
		}
		if c.ServerURL != "" && !validNotifyURL(c.ServerURL, true) {
			return errStr("ntfy server URL must be an http(s) URL without credentials, query or fragment.")
		}
		if strings.TrimSpace(c.ServerURL) != "" {
			if err := validateNotifyServerURL(c.ServerURL); err != nil {
				return err
			}
		}
	case "email":
		var c notify.EmailConfig
		_ = json.Unmarshal(cfg, &c)
		if !c.UseInstanceEmailSettings && !c.SMTPEnabled && !c.ResendEnabled {
			return errStr("Enable SMTP, Resend, or use instance email settings.")
		}
		if c.SMTPPort < 0 || c.SMTPPort > 65535 || c.SMTPTimeout < 0 || c.SMTPTimeout > 300 {
			return errStr("SMTP port/timeout out of range.")
		}
		recipients := strings.FieldsFunc(c.Recipients, func(r rune) bool {
			return r == ',' || r == ';' || r == '\n'
		})
		if len(recipients) > 20 {
			return errStr("At most 20 email recipients.")
		}
		for _, rcpt := range recipients {
			if !validEmailAddress(strings.TrimSpace(rcpt)) {
				return errStr("Invalid email recipient: " + strings.TrimSpace(rcpt))
			}
		}
	}
	return nil
}

// validateNotifyServerURL rejects server URLs that would smuggle
// credentials or a different path into the fixed /message or /<topic>
// suffix appended at send time. SSRF policy itself is enforced at send
// time by notify.URLPolicy (instance allowlist aware).
func validateNotifyServerURL(raw string) error {
	u := strings.TrimSpace(raw)
	lower := strings.ToLower(u)
	if !strings.HasPrefix(lower, "http://") && !strings.HasPrefix(lower, "https://") {
		return errStr("server URL must start with http:// or https://.")
	}
	if strings.ContainsAny(u, "@?# \t\r\n\\") {
		return errStr("server URL must not include credentials, query or fragment.")
	}
	return nil
}
