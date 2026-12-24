package mailer

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/mail"
	"net/smtp"
	"strings"
	"time"

	"github.com/dockfin/dockfin/internal/netsafe"
)

type Message struct {
	FromName string
	From     string
	To       []string
	Subject  string
	Body     string
}

type SMTPConfig struct {
	Host       string
	Port       int
	Encryption string // starttls | tls | none
	Username   string
	Password   string
	TimeoutSec int
}

// validateMessage rejects header injection (CR/LF in any header field) and
// malformed addresses before anything reaches the wire.
func validateMessage(msg Message) error {
	if msg.From == "" || len(msg.To) == 0 {
		return fmt.Errorf("from and to required")
	}
	for _, field := range append([]string{msg.FromName, msg.From, msg.Subject}, msg.To...) {
		if strings.ContainsAny(field, "\r\n\x00") {
			return fmt.Errorf("mail header contains a newline")
		}
	}
	if _, err := mail.ParseAddress(msg.From); err != nil {
		return fmt.Errorf("invalid from address")
	}
	for _, to := range msg.To {
		if _, err := mail.ParseAddress(to); err != nil {
			return fmt.Errorf("invalid recipient address")
		}
	}
	return nil
}

func fromHeader(msg Message) string {
	if msg.FromName == "" {
		return msg.From
	}
	// Quote/encode the display name so specials or non-ASCII cannot break the header.
	return (&mail.Address{Name: msg.FromName, Address: msg.From}).String()
}

func SendSMTP(ctx context.Context, cfg SMTPConfig, msg Message) error {
	cfg.Host = strings.TrimSpace(cfg.Host)
	if cfg.Host == "" || strings.ContainsAny(cfg.Host, " \t\r\n") || cfg.Port < 1 || cfg.Port > 65535 {
		return fmt.Errorf("smtp host/port required")
	}
	enc := strings.ToLower(strings.TrimSpace(cfg.Encryption))
	switch enc {
	case "", "none", "starttls", "tls":
	default:
		return fmt.Errorf("smtp encryption must be starttls, tls, or none")
	}
	if err := validateMessage(msg); err != nil {
		return err
	}
	timeout := time.Duration(cfg.TimeoutSec) * time.Second
	if cfg.TimeoutSec <= 0 || cfg.TimeoutSec > 300 {
		timeout = 30 * time.Second
	}
	subject := mime.QEncoding.Encode("utf-8", msg.Subject)
	payload := []byte(fmt.Sprintf(
		"From: %s\r\nTo: %s\r\nSubject: %s\r\nDate: %s\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=UTF-8\r\n\r\n%s",
		fromHeader(msg), strings.Join(msg.To, ", "), subject,
		time.Now().UTC().Format(time.RFC1123Z), msg.Body,
	))

	conn, err := dialSMTP(ctx, cfg.Host, cfg.Port, timeout)
	if err != nil {
		return err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(timeout))

	var client *smtp.Client
	if enc == "tls" {
		tlsConn := tls.Client(conn, &tls.Config{ServerName: cfg.Host, MinVersion: tls.VersionTLS12})
		if err := tlsConn.HandshakeContext(ctx); err != nil {
			return err
		}
		client, err = smtp.NewClient(tlsConn, cfg.Host)
	} else {
		client, err = smtp.NewClient(conn, cfg.Host)
	}
	if err != nil {
		return err
	}
	defer client.Close()

	if enc == "starttls" {
		ok, _ := client.Extension("STARTTLS")
		if !ok {
			return fmt.Errorf("smtp server does not offer STARTTLS; refusing to send in plaintext")
		}
		if err := client.StartTLS(&tls.Config{ServerName: cfg.Host, MinVersion: tls.VersionTLS12}); err != nil {
			return err
		}
	}
	if cfg.Username != "" {
		auth := smtp.PlainAuth("", cfg.Username, cfg.Password, cfg.Host)
		if err := client.Auth(auth); err != nil {
			return err
		}
	}
	if err := client.Mail(msg.From); err != nil {
		return err
	}
	for _, to := range msg.To {
		if err := client.Rcpt(to); err != nil {
			return err
		}
	}
	w, err := client.Data()
	if err != nil {
		return err
	}
	if _, err := w.Write(payload); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	return client.Quit()
}

// dialSMTP resolves the SMTP host and dials a checked address, so a
// team-admin-supplied host cannot be used to probe cloud metadata or
// link-local services from the control plane. Loopback/private/CGNAT
// stay allowed: self-hosted SMTP (Mailpit, an internal relay) is a
// legitimate configuration. The checked IP is dialed directly so a
// rebinding resolver cannot swap in a metadata address after the check;
// TLS ServerName and PlainAuth still use the configured host name.
func dialSMTP(ctx context.Context, host string, port int, timeout time.Duration) (net.Conn, error) {
	h := strings.TrimSuffix(strings.Trim(strings.ToLower(strings.TrimSpace(host)), "[]"), ".")
	if netsafe.BlockedMetadataHost(h) {
		return nil, fmt.Errorf("smtp host is not allowed")
	}
	var ips []net.IP
	if ip := netsafe.ParseIPLoose(h); ip != nil {
		ips = []net.IP{ip}
	} else if netsafe.LooksLikeIP(h) {
		return nil, fmt.Errorf("smtp host is not allowed")
	} else {
		resolved, err := net.DefaultResolver.LookupIPAddr(ctx, h)
		if err != nil {
			return nil, err
		}
		for _, a := range resolved {
			ips = append(ips, a.IP)
		}
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("smtp host did not resolve")
	}
	dialer := &net.Dialer{Timeout: timeout}
	var lastErr error
	for _, ip := range ips {
		if netsafe.AlwaysBlockedIP(ip) {
			lastErr = fmt.Errorf("smtp host is not allowed")
			continue
		}
		conn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(ip.String(), fmt.Sprint(port)))
		if err == nil {
			return conn, nil
		}
		lastErr = err
	}
	return nil, lastErr
}

func SendResend(ctx context.Context, apiKey string, msg Message) error {
	if apiKey == "" {
		return fmt.Errorf("resend api key required")
	}
	if err := validateMessage(msg); err != nil {
		return err
	}
	from := fromHeader(msg)
	body, _ := json.Marshal(map[string]any{
		"from":    from,
		"to":      msg.To,
		"subject": msg.Subject,
		"text":    msg.Body,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.resend.com/emails", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+apiKey)
	req.Header.Set("Content-Type", "application/json")
	res, err := (&http.Client{Timeout: 20 * time.Second}).Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if res.StatusCode >= 300 {
		return fmt.Errorf("resend HTTP %d: %s", res.StatusCode, strings.TrimSpace(string(b)))
	}
	return nil
}
