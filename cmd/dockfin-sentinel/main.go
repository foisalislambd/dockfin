package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// dockfin-sentinel pushes host metrics to the control plane.
func main() {
	base := strings.TrimRight(env("DOCKFIN_URL", ""), "/")
	token := env("DOCKFIN_TOKEN", "")
	serverID := env("DOCKFIN_SERVER_ID", "")
	if base == "" || serverID == "" || token == "" {
		fmt.Fprintln(os.Stderr, "DOCKFIN_URL, DOCKFIN_SERVER_ID and DOCKFIN_TOKEN required")
		os.Exit(1)
	}
	if err := validateBaseURL(base); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	interval := 30 * time.Second
	if n, err := strconv.Atoi(env("DOCKFIN_INTERVAL_SEC", "30")); err == nil && n >= 5 && n <= 3600 {
		interval = time.Duration(n) * time.Second
	}
	client := &http.Client{
		Timeout: 15 * time.Second,
		// Never follow a redirect with the bearer token to another host.
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	for {
		cpu, memUsed, memTotal, diskUsed, diskTotal := sampleHostMetrics()
		payload := map[string]any{
			"server_id":          serverID,
			"token":              token,
			"cpu_percent":        cpu,
			"memory_used_bytes":  memUsed,
			"memory_total_bytes": memTotal,
			"disk_used_bytes":    diskUsed,
			"disk_total_bytes":   diskTotal,
		}
		b, _ := json.Marshal(payload)
		req, err := http.NewRequest(http.MethodPost, base+"/api/v1/sentinel/metrics", bytes.NewReader(b))
		if err != nil {
			fmt.Fprintln(os.Stderr, "sentinel: build request:", err)
		} else {
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+token)
			resp, err := client.Do(req)
			if err != nil {
				fmt.Fprintln(os.Stderr, "sentinel: push failed:", err)
			} else {
				_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
				_ = resp.Body.Close()
				if resp.StatusCode >= 300 {
					fmt.Fprintf(os.Stderr, "sentinel: push rejected: HTTP %d\n", resp.StatusCode)
				}
			}
		}
		time.Sleep(interval)
	}
}

// validateBaseURL refuses to send the sentinel token over plaintext HTTP to a
// non-loopback host.
func validateBaseURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return fmt.Errorf("DOCKFIN_URL is not a valid URL")
	}
	if u.User != nil {
		return fmt.Errorf("DOCKFIN_URL must not contain credentials")
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("DOCKFIN_URL must not contain a query string or fragment")
	}
	if u.Scheme == "https" {
		return nil
	}
	if u.Scheme == "http" {
		host := u.Hostname()
		if host == "localhost" {
			return nil
		}
		if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
			return nil
		}
		return fmt.Errorf("DOCKFIN_URL must use https (http is allowed only for loopback)")
	}
	return fmt.Errorf("DOCKFIN_URL scheme must be http or https")
}

func env(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}

func stringsTrim(s string) string {
	return strings.TrimRight(s, "/")
}
