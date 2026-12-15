package secrets

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/dockfin/dockfin/internal/netsafe"
)

const (
	defaultTimeout = 10 * time.Second
	maxTimeout     = 30 * time.Second
	maxBody        = 8 << 20
)

const defaultDopplerAPI = "https://api.doppler.com"

// dopplerAPI is the Doppler API origin. Tests replace it with a local server.
var dopplerAPI = defaultDopplerAPI

// Metadata is the non-secret half of an integration token.
type Metadata struct {
	BaseURL        string `json:"base_url"`
	ClientID       string `json:"client_id"`
	Namespace      string `json:"namespace"`
	TimeoutSeconds int    `json:"timeout_seconds"`
}

// Settings selects the remote secret path for one resource.
type Settings struct {
	Project     string `json:"project"`
	Config      string `json:"config"`
	ProjectID   string `json:"project_id"`
	Environment string `json:"environment"`
	SecretPath  string `json:"secret_path"`
	Mount       string `json:"mount"`
	Path        string `json:"path"`
}

// Fetch loads secret values for a provider. Values stay in memory.
func Fetch(ctx context.Context, provider, token string, meta Metadata, settings Settings) (map[string]string, error) {
	provider = strings.ToLower(strings.TrimSpace(provider))
	timeout := timeoutOf(meta.TimeoutSeconds)
	// One deadline for the whole operation: login + fetch (+ the
	// Infisical v3 fallback) must not each get a fresh timeout.
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	switch provider {
	case "doppler":
		return fetchDoppler(ctx, token, settings, timeout)
	case "infisical":
		return fetchInfisical(ctx, token, meta, settings, timeout)
	case "vault":
		return fetchVault(ctx, token, meta, settings, timeout)
	default:
		return nil, fmt.Errorf("unsupported secret manager %q", provider)
	}
}

// Validate checks that the token can authenticate. It does not read secret values.
func Validate(ctx context.Context, provider, token string, meta Metadata) error {
	provider = strings.ToLower(strings.TrimSpace(provider))
	timeout := timeoutOf(meta.TimeoutSeconds)
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	switch provider {
	case "doppler":
		if strings.TrimSpace(token) == "" {
			return fmt.Errorf("doppler token is required")
		}
		_, err := doJSON(ctx, dopplerClient(timeout), http.MethodGet, dopplerAPI+"/v3/me", token, "bearer", nil, nil)
		if err != nil {
			return fmt.Errorf("doppler token was rejected")
		}
		return nil
	case "infisical":
		base, err := infisicalBase(meta)
		if err != nil {
			return err
		}
		if strings.TrimSpace(meta.ClientID) == "" || strings.TrimSpace(token) == "" {
			return fmt.Errorf("infisical client id and client secret are required")
		}
		if _, err := infisicalLogin(ctx, httpClient(timeout, true), base, meta.ClientID, token); err != nil {
			return fmt.Errorf("infisical login failed")
		}
		return nil
	case "vault":
		base, err := vaultBase(meta)
		if err != nil {
			return err
		}
		if strings.TrimSpace(token) == "" {
			return fmt.Errorf("vault token is required")
		}
		headers := vaultHeaders(token, meta.Namespace)
		if _, err := doJSON(ctx, httpClient(timeout, true), http.MethodGet, base+"/v1/auth/token/lookup-self", "", "", headers, nil); err != nil {
			return fmt.Errorf("vault token was rejected")
		}
		return nil
	default:
		return fmt.Errorf("unsupported secret manager %q", provider)
	}
}

// NormalizeMeta checks provider-specific metadata and fills defaults.
func NormalizeMeta(provider string, meta Metadata) (Metadata, error) {
	provider = strings.ToLower(strings.TrimSpace(provider))
	meta.BaseURL = strings.TrimSpace(meta.BaseURL)
	meta.ClientID = strings.TrimSpace(meta.ClientID)
	meta.Namespace = strings.TrimSpace(meta.Namespace)
	if meta.TimeoutSeconds != 0 && (meta.TimeoutSeconds < 1 || meta.TimeoutSeconds > int(maxTimeout/time.Second)) {
		return meta, fmt.Errorf("timeout must be between 1 and %d seconds", int(maxTimeout/time.Second))
	}
	if hasControl(meta.Namespace) {
		return meta, fmt.Errorf("namespace is invalid")
	}
	if hasControl(meta.ClientID) {
		return meta, fmt.Errorf("client id is invalid")
	}
	switch provider {
	case "doppler":
		meta.BaseURL = ""
		meta.ClientID = ""
		meta.Namespace = ""
		return meta, nil
	case "infisical":
		if meta.BaseURL == "" {
			meta.BaseURL = "https://app.infisical.com"
		}
		base, err := ValidateBaseURL(meta.BaseURL)
		if err != nil {
			return meta, err
		}
		meta.BaseURL = base
		if meta.ClientID == "" {
			return meta, fmt.Errorf("infisical client id is required")
		}
		meta.Namespace = ""
		return meta, nil
	case "vault":
		if meta.BaseURL == "" {
			return meta, fmt.Errorf("vault address is required")
		}
		base, err := ValidateBaseURL(meta.BaseURL)
		if err != nil {
			return meta, err
		}
		meta.BaseURL = base
		meta.ClientID = ""
		return meta, nil
	default:
		return meta, fmt.Errorf("unsupported secret manager %q", provider)
	}
}

// NormalizeSettings checks the per-resource source coordinates.
func NormalizeSettings(provider string, s Settings) (Settings, error) {
	provider = strings.ToLower(strings.TrimSpace(provider))
	s.Project = strings.TrimSpace(s.Project)
	s.Config = strings.TrimSpace(s.Config)
	s.ProjectID = strings.TrimSpace(s.ProjectID)
	s.Environment = strings.TrimSpace(s.Environment)
	s.SecretPath = strings.TrimSpace(s.SecretPath)
	s.Mount = strings.Trim(strings.TrimSpace(s.Mount), "/")
	s.Path = strings.Trim(strings.TrimSpace(s.Path), "/")
	switch provider {
	case "doppler":
		s.ProjectID, s.Environment, s.SecretPath, s.Mount, s.Path = "", "", "", "", ""
		return s, nil
	case "infisical":
		if s.ProjectID == "" || s.Environment == "" {
			return s, fmt.Errorf("infisical project id and environment are required")
		}
		if s.SecretPath == "" {
			s.SecretPath = "/"
		}
		if !strings.HasPrefix(s.SecretPath, "/") || hasDotDotSegment(s.SecretPath) || hasControl(s.SecretPath) {
			return s, fmt.Errorf("infisical secret path must start with /")
		}
		if hasControl(s.ProjectID) || hasControl(s.Environment) {
			return s, fmt.Errorf("infisical project id and environment are invalid")
		}
		s.Project, s.Config, s.Mount, s.Path = "", "", "", ""
		return s, nil
	case "vault":
		if s.Mount == "" {
			s.Mount = "secret"
		}
		if s.Path == "" || hasDotDotSegment(s.Mount) || hasDotDotSegment(s.Path) {
			return s, fmt.Errorf("vault mount and path are required")
		}
		if strings.ContainsAny(s.Mount+"/"+s.Path, "?#\\") || hasControl(s.Mount) || hasControl(s.Path) {
			return s, fmt.Errorf("vault path is invalid")
		}
		s.Project, s.Config, s.ProjectID, s.Environment, s.SecretPath = "", "", "", "", ""
		return s, nil
	default:
		return s, fmt.Errorf("unsupported secret manager %q", provider)
	}
}

func fetchDoppler(ctx context.Context, token string, settings Settings, timeout time.Duration) (map[string]string, error) {
	if strings.TrimSpace(token) == "" {
		return nil, fmt.Errorf("doppler token is required")
	}
	q := url.Values{"format": {"json"}}
	if settings.Project != "" {
		q.Set("project", settings.Project)
	}
	if settings.Config != "" {
		q.Set("config", settings.Config)
	}
	endpoint := dopplerAPI + "/v3/configs/config/secrets/download?" + q.Encode()
	body, err := doJSON(ctx, dopplerClient(timeout), http.MethodGet, endpoint, token, "bearer", nil, nil)
	if err != nil {
		return nil, fmt.Errorf("doppler: %w", err)
	}
	var raw map[string]any
	if err := decodeJSON(body, &raw); err != nil || raw == nil {
		return nil, fmt.Errorf("doppler returned an unexpected payload")
	}
	return stringifyMap(raw), nil
}

func fetchInfisical(ctx context.Context, clientSecret string, meta Metadata, settings Settings, timeout time.Duration) (map[string]string, error) {
	base, err := infisicalBase(meta)
	if err != nil {
		return nil, err
	}
	settings, err = NormalizeSettings("infisical", settings)
	if err != nil {
		return nil, err
	}
	client := httpClient(timeout, true)
	access, err := infisicalLogin(ctx, client, base, meta.ClientID, clientSecret)
	if err != nil {
		return nil, err
	}
	q := url.Values{
		"projectId":              {settings.ProjectID},
		"environment":            {settings.Environment},
		"secretPath":             {settings.SecretPath},
		"includeImports":         {"true"},
		"expandSecretReferences": {"true"},
		"viewSecretValue":        {"true"},
	}
	body, err := doJSON(ctx, client, http.MethodGet, base+"/api/v4/secrets?"+q.Encode(), access, "bearer", nil, nil)
	if err != nil && strings.Contains(err.Error(), "HTTP 404") {
		q = url.Values{
			"workspaceId":            {settings.ProjectID},
			"environment":            {settings.Environment},
			"secretPath":             {settings.SecretPath},
			"include_imports":        {"true"},
			"expandSecretReferences": {"true"},
			"viewSecretValue":        {"true"},
		}
		body, err = doJSON(ctx, client, http.MethodGet, base+"/api/v3/secrets/raw?"+q.Encode(), access, "bearer", nil, nil)
	}
	if err != nil {
		return nil, fmt.Errorf("infisical: %w", err)
	}
	var payload struct {
		Secrets []infisicalSecret `json:"secrets"`
		Imports []struct {
			Secrets []infisicalSecret `json:"secrets"`
		} `json:"imports"`
	}
	if err := decodeJSON(body, &payload); err != nil || (payload.Secrets == nil && payload.Imports == nil) {
		return nil, fmt.Errorf("infisical returned an unexpected payload")
	}
	out := map[string]string{}
	for _, imp := range payload.Imports {
		for _, s := range imp.Secrets {
			if s.Key != "" {
				out[s.Key] = s.Value
			}
		}
	}
	for _, s := range payload.Secrets {
		if s.Key != "" {
			out[s.Key] = s.Value
		}
	}
	return out, nil
}

type infisicalSecret struct {
	Key   string
	Value string
}

func (s *infisicalSecret) UnmarshalJSON(b []byte) error {
	var raw map[string]any
	if err := decodeJSON(b, &raw); err != nil {
		return err
	}
	if v, ok := raw["secretKey"].(string); ok {
		s.Key = v
	}
	s.Value = asString(raw["secretValue"])
	return nil
}

func infisicalLogin(ctx context.Context, client *http.Client, base, clientID, clientSecret string) (string, error) {
	payload, _ := json.Marshal(map[string]string{"clientId": clientID, "clientSecret": clientSecret})
	body, err := doJSON(ctx, client, http.MethodPost, base+"/api/v1/auth/universal-auth/login", "", "", nil, payload)
	if err != nil {
		return "", fmt.Errorf("infisical login failed")
	}
	var resp struct {
		AccessToken string `json:"accessToken"`
	}
	if err := json.Unmarshal(body, &resp); err != nil || resp.AccessToken == "" {
		return "", fmt.Errorf("infisical login failed")
	}
	return resp.AccessToken, nil
}

func fetchVault(ctx context.Context, token string, meta Metadata, settings Settings, timeout time.Duration) (map[string]string, error) {
	base, err := vaultBase(meta)
	if err != nil {
		return nil, err
	}
	settings, err = NormalizeSettings("vault", settings)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(token) == "" {
		return nil, fmt.Errorf("vault token is required")
	}
	endpoint := base + "/v1/" + escapePath(settings.Mount) + "/data/" + escapePath(settings.Path)
	body, err := doJSON(ctx, httpClient(timeout, true), http.MethodGet, endpoint, "", "", vaultHeaders(token, meta.Namespace), nil)
	if err != nil {
		return nil, fmt.Errorf("vault: %w", err)
	}
	var payload struct {
		Data struct {
			Data map[string]any `json:"data"`
		} `json:"data"`
	}
	if err := decodeJSON(body, &payload); err != nil || payload.Data.Data == nil {
		// A 200 without data.data (wrong mount type, soft-deleted
		// secret) must not look like "zero secrets" downstream.
		return nil, fmt.Errorf("vault returned an unexpected payload")
	}
	return stringifyMap(payload.Data.Data), nil
}

func vaultHeaders(token, namespace string) map[string]string {
	h := map[string]string{"X-Vault-Token": token}
	if strings.TrimSpace(namespace) != "" {
		h["X-Vault-Namespace"] = namespace
	}
	return h
}

func infisicalBase(meta Metadata) (string, error) {
	if strings.TrimSpace(meta.BaseURL) == "" {
		meta.BaseURL = "https://app.infisical.com"
	}
	return ValidateBaseURL(meta.BaseURL)
}

func vaultBase(meta Metadata) (string, error) {
	if strings.TrimSpace(meta.BaseURL) == "" {
		return "", fmt.Errorf("vault address is required")
	}
	return ValidateBaseURL(meta.BaseURL)
}

func timeoutOf(seconds int) time.Duration {
	if seconds <= 0 {
		return defaultTimeout
	}
	d := time.Duration(seconds) * time.Second
	if d > maxTimeout {
		return maxTimeout
	}
	return d
}

func stringifyMap(raw map[string]any) map[string]string {
	out := make(map[string]string, len(raw))
	for k, v := range raw {
		out[k] = asString(v)
	}
	return out
}

func asString(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case json.Number:
		return t.String()
	case nil:
		return ""
	default:
		b, err := json.Marshal(t)
		if err != nil {
			return ""
		}
		return string(b)
	}
}

func escapePath(p string) string {
	parts := strings.Split(p, "/")
	for i, part := range parts {
		parts[i] = url.PathEscape(part)
	}
	return strings.Join(parts, "/")
}

// dopplerClient is for the fixed public Doppler API. Unlike a
// self-hosted Vault/Infisical, it must never resolve to a private or
// loopback address: DNS rebinding there would hand the Doppler token to
// a service on the operator's own network. Tests point dopplerAPI at a
// loopback httptest server, which is the only non-default value.
func dopplerClient(timeout time.Duration) *http.Client {
	return httpClient(timeout, dopplerAPI != defaultDopplerAPI)
}

// httpClient builds a one-shot client. allowPrivate permits loopback /
// RFC1918 / ULA / CGNAT destinations (self-hosted managers); link-local
// and cloud-metadata addresses are always refused, at dial time, on the
// exact IP being dialed, so DNS rebinding between validation and dial
// cannot smuggle one in.
func httpClient(timeout time.Duration, allowPrivate bool) *http.Client {
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	transport := &http.Transport{
		Proxy: nil,
		// One request per client; keep-alive connections would
		// otherwise linger unclosed after every fetch.
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, fmt.Errorf("blocked address")
			}
			host = strings.TrimSuffix(strings.ToLower(host), ".")
			if blockedHostname(host) || looksLikeNumericIP(host) && netsafe.ParseIPLoose(host) == nil {
				return nil, fmt.Errorf("blocked host")
			}
			var ips []net.IP
			if ip := netsafe.ParseIPLoose(host); ip != nil {
				ips = []net.IP{ip}
			} else {
				resolved, err := net.DefaultResolver.LookupIPAddr(ctx, host)
				if err != nil {
					return nil, fmt.Errorf("host could not be resolved")
				}
				for _, ip := range resolved {
					ips = append(ips, ip.IP)
				}
			}
			if len(ips) == 0 {
				return nil, fmt.Errorf("no address")
			}
			// If DNS returns any blocked address, refuse the whole
			// name instead of silently skipping to a good one.
			for _, ip := range ips {
				if blockedIP(ip) || (!allowPrivate && isNonPublicIP(ip)) {
					return nil, fmt.Errorf("blocked address")
				}
			}
			var last error
			for _, ip := range ips {
				conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
				if err == nil {
					return conn, nil
				}
				last = err
			}
			if last == nil {
				last = fmt.Errorf("no address")
			}
			return nil, last
		},
		TLSClientConfig:        &tls.Config{MinVersion: tls.VersionTLS12},
		TLSHandshakeTimeout:    5 * time.Second,
		ResponseHeaderTimeout:  timeout,
		MaxResponseHeaderBytes: 1 << 20,
	}
	return &http.Client{
		Timeout:   timeout,
		Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			// Never follow a redirect with a bearer/Vault token to a
			// different origin.
			return http.ErrUseLastResponse
		},
	}
}

func doJSON(ctx context.Context, client *http.Client, method, endpoint, token, scheme string, headers map[string]string, payload []byte) ([]byte, error) {
	var body io.Reader
	if payload != nil {
		body = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return nil, fmt.Errorf("request failed")
	}
	req.Header.Set("Accept", "application/json")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	switch scheme {
	case "bearer":
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	res, err := client.Do(req)
	if err != nil {
		// The transport error can embed the endpoint; keep it generic.
		return nil, fmt.Errorf("request failed")
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxBody+1))
	if err != nil {
		return nil, fmt.Errorf("request failed")
	}
	if len(raw) > maxBody {
		return nil, fmt.Errorf("response too large")
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		msg := providerError(res.StatusCode, raw)
		// A provider (or a MITM on a plain-http LAN manager) must not
		// be able to echo our credential back into an error that gets
		// shown in the UI or written to logs.
		msg = redactSecrets(msg, token, headers)
		return nil, fmt.Errorf("%s", msg)
	}
	return raw, nil
}

func redactSecrets(msg, token string, headers map[string]string) string {
	secrets := []string{token}
	for _, v := range headers {
		secrets = append(secrets, v)
	}
	for _, secret := range secrets {
		if len(secret) >= 4 {
			msg = strings.ReplaceAll(msg, secret, "[redacted]")
		}
	}
	return msg
}

func providerError(status int, raw []byte) string {
	var payload map[string]any
	msg := ""
	if json.Unmarshal(raw, &payload) == nil {
		switch v := payload["message"].(type) {
		case string:
			msg = v
		}
		if msg == "" {
			if messages, ok := payload["messages"].([]any); ok && len(messages) > 0 {
				if s, ok := messages[0].(string); ok {
					msg = s
				}
			}
		}
		if msg == "" {
			if errors, ok := payload["errors"].([]any); ok && len(errors) > 0 {
				if s, ok := errors[0].(string); ok {
					msg = s
				}
			}
		}
	}
	// Strip every control character (not just \n) so a provider message
	// cannot forge log lines, then truncate on a rune boundary.
	msg = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, msg)
	msg = strings.TrimSpace(msg)
	if runes := []rune(msg); len(runes) > 180 {
		msg = string(runes[:180])
	}
	if msg == "" {
		return fmt.Sprintf("HTTP %d", status)
	}
	return fmt.Sprintf("HTTP %d: %s", status, msg)
}

// decodeJSON is json.Unmarshal with UseNumber, so a numeric secret such
// as 9007199254740993 is not silently rounded through float64.
func decodeJSON(body []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	return dec.Decode(v)
}

func hasControl(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

// hasDotDotSegment reports a literal ".." path segment. A name such as
// "app/..hidden" is not traversal and stays allowed.
func hasDotDotSegment(p string) bool {
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." {
			return true
		}
	}
	return false
}
