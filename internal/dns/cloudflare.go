package dns

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type CloudflareClient struct {
	Token string
	HTTP  *http.Client
	// Base overrides the API origin in tests. Empty uses the public Cloudflare API.
	Base string
}

func NewCloudflare(token string) *CloudflareClient {
	return &CloudflareClient{
		Token: strings.TrimSpace(token),
		HTTP:  &http.Client{Timeout: 20 * time.Second},
	}
}

type UpsertResult struct {
	Zone     string `json:"zone"`
	Name     string `json:"name"`
	Type     string `json:"type"`
	Content  string `json:"content"`
	Action   string `json:"action"`
	RecordID string `json:"record_id"`
}

// UpsertA creates or updates an A record for hostname pointing at ipv4.
func (c *CloudflareClient) UpsertA(hostname, ipv4 string) (*UpsertResult, error) {
	hostname = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(hostname)), ".")
	ipv4 = strings.TrimSpace(ipv4)
	if hostname == "" || ipv4 == "" {
		return nil, fmt.Errorf("hostname and ipv4 required")
	}
	if !validDNSName(strings.TrimPrefix(hostname, "*.")) {
		return nil, fmt.Errorf("invalid hostname")
	}
	if ip := net.ParseIP(ipv4); ip == nil || ip.To4() == nil {
		return nil, fmt.Errorf("invalid ipv4 address")
	} else {
		ipv4 = ip.To4().String()
	}
	if c.Token == "" {
		return nil, fmt.Errorf("cloudflare token required")
	}
	zoneName, zoneID, err := c.resolveZone(hostname)
	if err != nil {
		return nil, err
	}
	existingID, err := c.findA(zoneID, hostname)
	if err != nil {
		return nil, err
	}
	body := map[string]any{
		"type":    "A",
		"name":    hostname,
		"content": ipv4,
		"ttl":     1, // auto
		"proxied": false,
	}
	raw, _ := json.Marshal(body)
	if existingID != "" {
		if err := c.do("PUT", "/zones/"+url.PathEscape(zoneID)+"/dns_records/"+url.PathEscape(existingID), raw, nil); err != nil {
			return nil, err
		}
		return &UpsertResult{Zone: zoneName, Name: hostname, Type: "A", Content: ipv4, Action: "updated", RecordID: existingID}, nil
	}
	var created struct {
		Result struct {
			ID string `json:"id"`
		} `json:"result"`
	}
	if err := c.do("POST", "/zones/"+url.PathEscape(zoneID)+"/dns_records", raw, &created); err != nil {
		return nil, err
	}
	return &UpsertResult{Zone: zoneName, Name: hostname, Type: "A", Content: ipv4, Action: "created", RecordID: created.Result.ID}, nil
}

func zoneFromHost(host string) string {
	cands := candidateZones(host)
	if len(cands) == 0 {
		return host
	}
	return cands[0]
}

func candidateZones(host string) []string {
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	parts := strings.Split(host, ".")
	if len(parts) < 2 {
		if host == "" {
			return nil
		}
		return []string{host}
	}
	out := make([]string, 0, len(parts)-1)
	for i := 0; i <= len(parts)-2; i++ {
		out = append(out, strings.Join(parts[i:], "."))
	}
	return out
}

func (c *CloudflareClient) resolveZone(hostname string) (string, string, error) {
	var last error
	for _, name := range candidateZones(hostname) {
		id, err := c.zoneID(name)
		if err == nil {
			return name, id, nil
		}
		last = err
	}
	if last != nil {
		return "", "", last
	}
	return "", "", fmt.Errorf("cloudflare zone not found for %q", hostname)
}

func (c *CloudflareClient) zoneID(zoneName string) (string, error) {
	var out struct {
		Result []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"result"`
		Success bool `json:"success"`
	}
	if err := c.do("GET", "/zones?name="+url.QueryEscape(zoneName)+"&status=active", nil, &out); err != nil {
		return "", err
	}
	for _, z := range out.Result {
		if strings.EqualFold(strings.TrimSuffix(z.Name, "."), zoneName) && z.ID != "" {
			return z.ID, nil
		}
	}
	// No single-result fallback: writing into a zone whose name does not
	// match the candidate could publish the record in the wrong zone.
	return "", fmt.Errorf("cloudflare zone %q not found (token needs Zone:Read + DNS:Edit)", zoneName)
}

func (c *CloudflareClient) findA(zoneID, hostname string) (string, error) {
	var out struct {
		Result []struct {
			ID   string `json:"id"`
			Type string `json:"type"`
			Name string `json:"name"`
		} `json:"result"`
	}
	if err := c.do("GET", "/zones/"+url.PathEscape(zoneID)+"/dns_records?type=A&per_page=100&name="+url.QueryEscape(hostname), nil, &out); err != nil {
		return "", err
	}
	for _, rec := range out.Result {
		// Only an exact name/type match may be overwritten; a fuzzy first
		// result could be another tenant record in the same zone.
		if strings.EqualFold(rec.Type, "A") &&
			strings.EqualFold(strings.TrimSuffix(rec.Name, "."), hostname) && rec.ID != "" {
			return rec.ID, nil
		}
	}
	return "", nil
}

func (c *CloudflareClient) base() string {
	if strings.TrimSpace(c.Base) != "" {
		return strings.TrimRight(c.Base, "/")
	}
	return "https://api.cloudflare.com/client/v4"
}

type CFZone struct {
	ID   string
	Name string
}

// ListZones returns active zones, following Cloudflare pagination.
func (c *CloudflareClient) ListZones() ([]CFZone, error) {
	if c.Token == "" {
		return nil, fmt.Errorf("cloudflare token required")
	}
	var all []CFZone
	for page := 1; page <= 50; page++ {
		var out struct {
			Result []struct {
				ID   string `json:"id"`
				Name string `json:"name"`
			} `json:"result"`
			ResultInfo struct {
				TotalPages int `json:"total_pages"`
			} `json:"result_info"`
		}
		path := fmt.Sprintf("/zones?status=active&per_page=50&page=%d", page)
		if err := c.do("GET", path, nil, &out); err != nil {
			return nil, err
		}
		for _, z := range out.Result {
			name := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(z.Name)), ".")
			if z.ID == "" || name == "" {
				continue
			}
			all = append(all, CFZone{ID: z.ID, Name: name})
		}
		if out.ResultInfo.TotalPages == 0 || page >= out.ResultInfo.TotalPages {
			break
		}
	}
	return all, nil
}

// ListAddressRecords returns A, AAAA, and CNAME records for hostname.
func (c *CloudflareClient) ListAddressRecords(zoneID, hostname string) ([]RemoteRecord, error) {
	hostname = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(hostname)), ".")
	var recs []RemoteRecord
	for page := 1; page <= 50; page++ {
		path := fmt.Sprintf("/zones/%s/dns_records?per_page=100&page=%d&name=%s",
			url.PathEscape(zoneID), page, url.QueryEscape(hostname))
		var out struct {
			Result     []RemoteRecord `json:"result"`
			ResultInfo struct {
				TotalPages int `json:"total_pages"`
			} `json:"result_info"`
		}
		if err := c.do("GET", path, nil, &out); err != nil {
			return nil, err
		}
		for _, rec := range out.Result {
			switch strings.ToUpper(rec.Type) {
			case "A", "AAAA", "CNAME":
				rec.Name = strings.TrimSuffix(strings.ToLower(rec.Name), ".")
				rec.Type = strings.ToUpper(rec.Type)
				if rec.Name != hostname {
					continue
				}
				recs = append(recs, rec)
			}
		}
		if out.ResultInfo.TotalPages == 0 || page >= out.ResultInfo.TotalPages {
			break
		}
	}
	return recs, nil
}

// CreateRecord creates a DNS record and returns the provider record id.
func (c *CloudflareClient) CreateRecord(zoneID string, rec RemoteRecord) (string, error) {
	rec.Type = strings.ToUpper(strings.TrimSpace(rec.Type))
	rec.Name = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(rec.Name)), ".")
	rec.Content = strings.TrimSpace(rec.Content)
	if zoneID == "" || !validDNSName(strings.TrimPrefix(rec.Name, "*.")) || len(rec.Comment) > 512 {
		return "", fmt.Errorf("invalid dns record")
	}
	switch rec.Type {
	case "A":
		if ip := net.ParseIP(rec.Content); ip == nil || ip.To4() == nil {
			return "", fmt.Errorf("invalid A record content")
		}
	case "AAAA":
		if ip := net.ParseIP(rec.Content); ip == nil || ip.To4() != nil {
			return "", fmt.Errorf("invalid AAAA record content")
		}
	case "CNAME":
		if !validDNSName(strings.TrimSuffix(strings.ToLower(rec.Content), ".")) {
			return "", fmt.Errorf("invalid CNAME record content")
		}
	default:
		return "", fmt.Errorf("unsupported dns record type %q", rec.Type)
	}
	body := map[string]any{
		"type":    rec.Type,
		"name":    rec.Name,
		"content": rec.Content,
		"ttl":     1,
		"proxied": false,
		"comment": rec.Comment,
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return "", err
	}
	var created struct {
		Result struct {
			ID string `json:"id"`
		} `json:"result"`
	}
	if err := c.do("POST", "/zones/"+url.PathEscape(zoneID)+"/dns_records", raw, &created); err != nil {
		return "", err
	}
	if created.Result.ID == "" {
		return "", fmt.Errorf("cloudflare API: create returned no record id")
	}
	return created.Result.ID, nil
}

// UpdateContent changes only the record content. The ownership comment is left as stored.
func (c *CloudflareClient) UpdateContent(zoneID, recordID, content string) error {
	content = strings.TrimSpace(content)
	if zoneID == "" || recordID == "" || content == "" || strings.ContainsAny(content, " \t\r\n") {
		return fmt.Errorf("invalid dns record update")
	}
	raw, err := json.Marshal(map[string]string{"content": content})
	if err != nil {
		return err
	}
	return c.do("PATCH", "/zones/"+url.PathEscape(zoneID)+"/dns_records/"+url.PathEscape(recordID), raw, nil)
}

// GetRecord loads one DNS record.
func (c *CloudflareClient) GetRecord(zoneID, recordID string) (RemoteRecord, error) {
	var out struct {
		Result RemoteRecord `json:"result"`
	}
	if err := c.do("GET", "/zones/"+url.PathEscape(zoneID)+"/dns_records/"+url.PathEscape(recordID), nil, &out); err != nil {
		return RemoteRecord{}, err
	}
	out.Result.Type = strings.ToUpper(out.Result.Type)
	out.Result.Name = strings.TrimSuffix(strings.ToLower(out.Result.Name), ".")
	return out.Result, nil
}

// DeleteRecord removes a DNS record.
func (c *CloudflareClient) DeleteRecord(zoneID, recordID string) error {
	return c.do("DELETE", "/zones/"+url.PathEscape(zoneID)+"/dns_records/"+url.PathEscape(recordID), nil, nil)
}

// redact removes the API token from any provider text before it can reach
// an error, log, or API response.
func (c *CloudflareClient) redact(s string) string {
	if c != nil && c.Token != "" {
		s = strings.ReplaceAll(s, c.Token, "[redacted]")
	}
	if len(s) > 512 {
		s = s[:512] + "…"
	}
	return s
}

func (c *CloudflareClient) do(method, path string, body []byte, dest any) error {
	if c == nil {
		return fmt.Errorf("cloudflare client required")
	}
	base := c.base()
	// The bearer token must only go to the Cloudflare API over https (or a
	// loopback test server). A configured base with userinfo could disguise
	// the real host the token is sent to.
	if u, err := url.Parse(base); err != nil || u.Hostname() == "" || u.User != nil ||
		u.RawQuery != "" || u.Fragment != "" ||
		!(u.Scheme == "https" || u.Scheme == "http" && isLoopbackHost(u.Hostname())) {
		return fmt.Errorf("invalid cloudflare api base")
	}
	var rdr io.Reader
	if len(body) > 0 {
		rdr = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, base+path, rdr)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	req.Header.Set("Content-Type", "application/json")
	client := c.HTTP
	if client == nil {
		client = &http.Client{Timeout: 20 * time.Second}
	} else {
		clone := *client
		client = &clone
	}
	prev := client.CheckRedirect
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return fmt.Errorf("too many redirects")
		}
		last := via[len(via)-1]
		if !strings.EqualFold(req.URL.Host, last.URL.Host) ||
			(last.URL.Scheme == "https" && req.URL.Scheme != "https") {
			req.Header.Del("Authorization")
			req.URL.User = nil
		}
		if prev != nil {
			return prev(req, via)
		}
		return nil
	}
	res, err := client.Do(req)
	if err != nil {
		// Do not return url.Error verbatim; keep only the cause.
		if uerr, ok := err.(*url.Error); ok && uerr.Err != nil {
			return fmt.Errorf("cloudflare API: %w", uerr.Err)
		}
		return fmt.Errorf("cloudflare API request failed")
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return fmt.Errorf("cloudflare API HTTP %d: %s", res.StatusCode, c.redact(strings.TrimSpace(string(raw))))
	}
	var check struct {
		Success *bool `json:"success"`
		Errors  []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(raw, &check); err == nil && check.Success != nil && !*check.Success {
		msg := "request failed"
		if len(check.Errors) > 0 && check.Errors[0].Message != "" {
			msg = check.Errors[0].Message
		}
		return fmt.Errorf("cloudflare API: %s", c.redact(msg))
	}
	if dest == nil {
		return nil
	}
	return json.Unmarshal(raw, dest)
}

func isLoopbackHost(host string) bool {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
