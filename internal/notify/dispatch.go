package notify

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/dockfin/dockfin/internal/mailer"
	"github.com/dockfin/dockfin/internal/store"
	"github.com/google/uuid"
)

// Dispatcher sends events to all enabled team notification channels.
type Dispatcher struct {
	Store *store.Store
}

func (d *Dispatcher) Send(ctx context.Context, teamID uuid.UUID, event Event) {
	if d == nil || d.Store == nil {
		return
	}
	event.TeamID = teamID.String()
	if !event.Critical {
		event.Critical = IsCritical(event.Type)
	}
	settings, err := d.Store.ListEnabledNotifications(ctx, teamID)
	if err != nil {
		return
	}
	for _, n := range settings {
		if event.Type != "test" && !EventAllowed(n.Events, event.Type) {
			continue
		}
		cfgJSON, err := d.Store.Box.DecryptString(n.ConfigEnc)
		if err != nil || cfgJSON == "" {
			cfgJSON = "{}"
		}
		d.sendAndRecord(ctx, teamID, n.Channel, cfgJSON, event)
	}
}

// SendToChannels delivers to the named enabled channels only (alert-rule
// routing). An empty list means every enabled channel. The per-channel
// event matrix is bypassed: the alert rule itself is the routing decision,
// so a rule pointing at a channel must not be silently dropped because the
// channel's event selection predates alert events. Every attempt is
// recorded in the delivery history.
func (d *Dispatcher) SendToChannels(ctx context.Context, teamID uuid.UUID, channels []string, event Event) {
	if d == nil || d.Store == nil {
		return
	}
	event.TeamID = teamID.String()
	if !event.Critical {
		event.Critical = IsCritical(event.Type)
	}
	settings, err := d.Store.ListEnabledNotifications(ctx, teamID)
	if err != nil {
		return
	}
	want := map[string]bool{}
	for _, c := range channels {
		want[strings.ToLower(strings.TrimSpace(c))] = true
	}
	for _, n := range settings {
		if len(want) > 0 && !want[n.Channel] {
			continue
		}
		cfgJSON, err := d.Store.Box.DecryptString(n.ConfigEnc)
		if err != nil || cfgJSON == "" {
			cfgJSON = "{}"
		}
		d.sendAndRecord(ctx, teamID, n.Channel, cfgJSON, event)
	}
}

// sendAndRecord sends on one channel and appends a delivery-history row
// (title + status + sanitized error only; never config or message body).
func (d *Dispatcher) sendAndRecord(ctx context.Context, teamID uuid.UUID, channel, cfgJSON string, event Event) {
	err := d.sendChannel(ctx, teamID, channel, cfgJSON, event)
	row := store.NotificationDelivery{
		TeamID: teamID, Channel: channel, EventType: event.Type,
		Title: event.Title, Status: "sent",
	}
	if err != nil {
		row.Status = "failed"
		row.Error = err.Error()
	}
	if event.AlertRuleID != "" {
		if id, perr := uuid.Parse(event.AlertRuleID); perr == nil {
			row.AlertRuleID = &id
		}
	}
	_ = d.Store.InsertNotificationDelivery(ctx, row)
}

func (d *Dispatcher) SendChannel(ctx context.Context, teamID uuid.UUID, channel, cfgJSON string, event Event) error {
	event.TeamID = teamID.String()
	if !event.Critical {
		event.Critical = IsCritical(event.Type)
	}
	err := d.sendChannel(ctx, teamID, channel, cfgJSON, event)
	if d != nil && d.Store != nil {
		row := store.NotificationDelivery{
			TeamID: teamID, Channel: channel, EventType: event.Type,
			Title: event.Title, Status: "sent",
		}
		if err != nil {
			row.Status = "failed"
			row.Error = err.Error()
		}
		_ = d.Store.InsertNotificationDelivery(ctx, row)
	}
	return err
}

func (d *Dispatcher) sendChannel(ctx context.Context, teamID uuid.UUID, channel, cfgJSON string, event Event) error {
	policy := URLPolicy{}
	if st, err := d.Store.GetInstanceSettings(ctx); err == nil {
		policy.AllowLocalhost = st.WebhookAllowLocalhost
		policy.AllowedHosts = ParseAllowedHosts(st.WebhookAllowedInternalHosts)
	}
	switch channel {
	case "webhook":
		var cfg WebhookConfig
		_ = json.Unmarshal([]byte(cfgJSON), &cfg)
		return SendWebhook(ctx, cfg, event, policy)
	case "discord":
		var cfg DiscordConfig
		_ = json.Unmarshal([]byte(cfgJSON), &cfg)
		return SendDiscord(ctx, cfg, event, policy)
	case "slack":
		var cfg SlackConfig
		_ = json.Unmarshal([]byte(cfgJSON), &cfg)
		return SendSlack(ctx, cfg, event, policy)
	case "telegram":
		var cfg TelegramConfig
		_ = json.Unmarshal([]byte(cfgJSON), &cfg)
		return SendTelegram(ctx, cfg, event)
	case "pushover":
		var cfg PushoverConfig
		_ = json.Unmarshal([]byte(cfgJSON), &cfg)
		return SendPushover(ctx, cfg, event)
	case "gotify":
		var cfg GotifyConfig
		_ = json.Unmarshal([]byte(cfgJSON), &cfg)
		return SendGotify(ctx, cfg, event, policy)
	case "ntfy":
		var cfg NtfyConfig
		_ = json.Unmarshal([]byte(cfgJSON), &cfg)
		return SendNtfy(ctx, cfg, event, policy)
	case "email":
		var cfg EmailConfig
		_ = json.Unmarshal([]byte(cfgJSON), &cfg)
		if cfg.IncludeCommitDetails && strings.TrimSpace(event.Commit) != "" {
			event.Message = strings.TrimSpace(event.Message + "\n" + event.Commit)
		}
		return d.sendEmail(ctx, teamID, cfg, event)
	default:
		return nil
	}
}

func (d *Dispatcher) sendEmail(ctx context.Context, teamID uuid.UUID, cfg EmailConfig, event Event) error {
	to := parseRecipients(cfg.Recipients)
	if len(to) == 0 {
		emails, err := d.Store.TeamMemberEmails(ctx, teamID)
		if err != nil {
			return err
		}
		to = emails
	}
	if len(to) == 0 {
		return fmt.Errorf("no email recipients (add team members or set recipients)")
	}

	msg := mailer.Message{
		FromName: cfg.SMTPFromName,
		From:     cfg.SMTPFromAddress,
		To:       to,
		Subject:  "Dockfin: " + event.Title,
		Body:     event.Message + "\n\n— Dockfin",
	}

	if cfg.UseInstanceEmailSettings {
		inst, err := d.Store.GetInstanceSettings(ctx)
		if err != nil {
			return err
		}
		user, pass, resendKey, err := d.Store.SMTPMaterial(ctx)
		if err != nil {
			return err
		}
		msg.FromName = inst.SMTPFromName
		msg.From = inst.SMTPFromAddress
		if msg.From == "" {
			return fmt.Errorf("instance email from address is not configured")
		}
		if inst.ResendEnabled {
			if resendKey == "" {
				return fmt.Errorf("instance Resend API key is not configured")
			}
			return mailer.SendResend(ctx, resendKey, msg)
		}
		if inst.SMTPEnabled {
			if inst.SMTPHost == "" {
				return fmt.Errorf("instance SMTP host is not configured")
			}
			timeout := 30
			if inst.SMTPTimeout != nil {
				timeout = *inst.SMTPTimeout
			}
			return mailer.SendSMTP(ctx, mailer.SMTPConfig{
				Host:       inst.SMTPHost,
				Port:       inst.SMTPPort,
				Encryption: inst.SMTPEncryption,
				Username:   user,
				Password:   pass,
				TimeoutSec: timeout,
			}, msg)
		}
		return fmt.Errorf("instance email is not enabled (configure SMTP or Resend in Settings → Email)")
	}

	if msg.From == "" {
		return fmt.Errorf("from address is required")
	}
	if cfg.ResendEnabled {
		if cfg.ResendAPIKey == "" {
			return fmt.Errorf("resend api key required")
		}
		return mailer.SendResend(ctx, cfg.ResendAPIKey, msg)
	}
	if cfg.SMTPEnabled {
		port := cfg.SMTPPort
		if port == 0 {
			port = 587
		}
		timeout := cfg.SMTPTimeout
		if timeout == 0 {
			timeout = 30
		}
		enc := cfg.SMTPEncryption
		if enc == "" {
			enc = "starttls"
		}
		if cfg.SMTPHost == "" {
			return fmt.Errorf("smtp host required")
		}
		return mailer.SendSMTP(ctx, mailer.SMTPConfig{
			Host:       cfg.SMTPHost,
			Port:       port,
			Encryption: enc,
			Username:   cfg.SMTPUsername,
			Password:   cfg.SMTPPassword,
			TimeoutSec: timeout,
		}, msg)
	}
	return fmt.Errorf("enable SMTP, Resend, or use instance email settings")
}

func parseRecipients(s string) []string {
	parts := strings.FieldsFunc(s, func(r rune) bool {
		return r == ',' || r == ';' || r == '\n'
	})
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}
