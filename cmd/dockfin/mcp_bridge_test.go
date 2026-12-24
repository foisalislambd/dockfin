package main

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestMCPBridgeLoop(t *testing.T) {
	var auths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auths = append(auths, r.Header.Get("Authorization"))
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), "notifications/") {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("{\n  \"jsonrpc\": \"2.0\", \"id\": 1, \"result\": {}\n}\n"))
	}))
	defer srv.Close()

	in := strings.NewReader(
		"{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"ping\"}\n" +
			"{\"jsonrpc\":\"2.0\",\"method\":\"notifications/initialized\"}\n" +
			"not-json\n")
	var out bytes.Buffer
	if err := mcpBridgeLoop(context.Background(), srv.Client(), srv.URL, "dfmcp_test", in, &out); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("expected response + parse error, got %q", out.String())
	}
	if lines[0] != `{"jsonrpc":"2.0","id":1,"result":{}}` {
		t.Fatalf("compacted response %q", lines[0])
	}
	if !strings.Contains(lines[1], "-32700") {
		t.Fatalf("parse error line %q", lines[1])
	}
	for _, auth := range auths {
		if auth != "Bearer dfmcp_test" {
			t.Fatalf("auth header %q", auth)
		}
	}
}

func TestMCPBridgeRequiresToken(t *testing.T) {
	t.Setenv("DOCKFIN_MCP_TOKEN", "")
	t.Setenv("DOCKFIN_MCP_URL", "")
	if err := runMCPBridge(); err == nil || !strings.Contains(err.Error(), "DOCKFIN_MCP_TOKEN") {
		t.Fatalf("%v", err)
	}
	t.Setenv("DOCKFIN_MCP_TOKEN", "dfmcp_x")
	t.Setenv("DOCKFIN_MCP_URL", "ftp://example.com/mcp")
	if err := runMCPBridge(); err == nil || !strings.Contains(err.Error(), "DOCKFIN_MCP_URL") {
		t.Fatalf("%v", err)
	}
	t.Setenv("DOCKFIN_MCP_URL", "https://user:pass@panel.example.com/mcp")
	if err := runMCPBridge(); err == nil || !strings.Contains(err.Error(), "credentials") {
		t.Fatalf("userinfo URL accepted: %v", err)
	}
	if !isLoopbackHost("127.0.0.1") || !isLoopbackHost("localhost") || isLoopbackHost("203.0.113.9") {
		t.Fatal("isLoopbackHost wrong")
	}
}

func TestMCPBridgeRejectsPlaintextRemoteAndWrongToken(t *testing.T) {
	t.Setenv("DOCKFIN_MCP_TOKEN", "dfmcp_x")
	t.Setenv("DOCKFIN_MCP_URL", "http://panel.example.com/mcp")
	if err := runMCPBridge(); err == nil || !strings.Contains(err.Error(), "https") {
		t.Fatalf("plaintext remote URL must be rejected: %v", err)
	}
	t.Setenv("DOCKFIN_MCP_URL", "https://user:pass@panel.example.com/mcp")
	if err := runMCPBridge(); err == nil || !strings.Contains(err.Error(), "DOCKFIN_MCP_URL") {
		t.Fatalf("userinfo URL must be rejected: %v", err)
	}
	t.Setenv("DOCKFIN_MCP_TOKEN", "dfin_resttoken")
	t.Setenv("DOCKFIN_MCP_URL", "https://panel.example.com/mcp")
	if err := runMCPBridge(); err == nil || !strings.Contains(err.Error(), "dfmcp_") {
		t.Fatalf("REST token must be rejected: %v", err)
	}
	if !isLoopbackHost("127.0.0.1") || !isLoopbackHost("localhost") || isLoopbackHost("panel.example.com") {
		t.Fatal("isLoopbackHost")
	}
}
