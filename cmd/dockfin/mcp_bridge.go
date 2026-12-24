package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// dockfin mcp — stdio bridge to a Dockfin MCP HTTP endpoint, for MCP
// clients that only speak stdio (newline-delimited JSON-RPC).
//
//	DOCKFIN_MCP_URL    endpoint (default http://127.0.0.1:8000/mcp)
//	DOCKFIN_MCP_TOKEN  dfmcp_… token (required)
//
// Each stdin line is POSTed verbatim; each response body is written as one
// stdout line. Notifications (202 / empty body) produce no output. All
// diagnostics go to stderr; stdout carries protocol frames only. The token
// is sent as a Bearer header and never logged.

const defaultMCPURL = "http://127.0.0.1:8000/mcp"

// maxMCPLine bounds one stdio frame; the server caps bodies at 1 MiB.
const maxMCPLine = 1 << 20

func runMCPBridge() error {
	endpoint := strings.TrimSpace(os.Getenv("DOCKFIN_MCP_URL"))
	if endpoint == "" {
		endpoint = defaultMCPURL
	}
	token := strings.TrimSpace(os.Getenv("DOCKFIN_MCP_TOKEN"))
	if token == "" {
		return errors.New("DOCKFIN_MCP_TOKEN is required (create an MCP token in Dockfin settings)")
	}
	u, err := url.Parse(endpoint)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
		return errors.New("DOCKFIN_MCP_URL must be an http(s) URL without credentials")
	}
	// The bearer token must not cross the network in plaintext: plain
	// http is only for a loopback panel.
	if u.Scheme == "http" && !isLoopbackHost(u.Hostname()) {
		return errors.New("DOCKFIN_MCP_URL must use https for non-loopback hosts (the MCP token would be sent in plaintext)")
	}
	if !strings.HasPrefix(token, "dfmcp_") {
		return errors.New("DOCKFIN_MCP_TOKEN must be an MCP token (dfmcp_...)")
	}
	client := &http.Client{
		Timeout: 120 * time.Second,
		// Never follow redirects with the Authorization header attached.
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	return mcpBridgeLoop(context.Background(), client, endpoint, token, os.Stdin, os.Stdout)
}

// mcpBridgeLoop is the testable core of the stdio bridge.
func mcpBridgeLoop(ctx context.Context, client *http.Client, endpoint, token string, in io.Reader, out io.Writer) error {
	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 0, 64<<10), maxMCPLine)
	writer := bufio.NewWriter(out)
	defer writer.Flush()
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		if !json.Valid(line) {
			// Still answer in-protocol so the client is not left hanging.
			if err := writeMCPLine(writer, []byte(`{"jsonrpc":"2.0","id":null,"error":{"code":-32700,"message":"invalid JSON"}}`)); err != nil {
				return err
			}
			continue
		}
		respBody, status, err := mcpBridgePost(ctx, client, endpoint, token, line)
		if err != nil {
			// Transport failure: answer the request (if it has an id) with
			// an internal error instead of dying mid-session.
			if id := mcpRequestID(line); id != nil {
				frame, _ := json.Marshal(map[string]any{
					"jsonrpc": "2.0", "id": id,
					"error": map[string]any{"code": -32603, "message": "dockfin mcp bridge: server unreachable"},
				})
				if werr := writeMCPLine(writer, frame); werr != nil {
					return werr
				}
			}
			fmt.Fprintln(os.Stderr, "dockfin mcp: request failed (server unreachable)")
			continue
		}
		if status == http.StatusAccepted || len(bytes.TrimSpace(respBody)) == 0 {
			continue // notification: no output
		}
		if status < 200 || status >= 300 {
			fmt.Fprintf(os.Stderr, "dockfin mcp: server answered HTTP %d\n", status)
			if id := mcpRequestID(line); id != nil {
				frame, _ := json.Marshal(map[string]any{
					"jsonrpc": "2.0", "id": id,
					"error": map[string]any{"code": -32603, "message": fmt.Sprintf("dockfin mcp server answered HTTP %d", status)},
				})
				if err := writeMCPLine(writer, frame); err != nil {
					return err
				}
			}
			continue
		}
		// Normalise to a single line (server already sends compact JSON,
		// but pretty-printed bodies would break newline framing).
		var compact bytes.Buffer
		if err := json.Compact(&compact, respBody); err != nil {
			fmt.Fprintln(os.Stderr, "dockfin mcp: non-JSON response from server")
			continue
		}
		if err := writeMCPLine(writer, compact.Bytes()); err != nil {
			return err
		}
	}
	return scanner.Err()
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	return ip != nil && ip.IsLoopback()
}

func writeMCPLine(writer *bufio.Writer, line []byte) error {
	if _, err := writer.Write(line); err != nil {
		return err
	}
	if err := writer.WriteByte('\n'); err != nil {
		return err
	}
	return writer.Flush()
}

func mcpBridgePost(ctx context.Context, client *http.Client, endpoint, token string, line []byte) ([]byte, int, error) {
	reqCtx, cancel := context.WithTimeout(ctx, 120*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, bytes.NewReader(line))
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	return body, resp.StatusCode, err
}

// mcpRequestID extracts the id of a single (non-batch) request, or nil for
// notifications/batches/unparseable frames.
func mcpRequestID(line []byte) json.RawMessage {
	var req struct {
		ID json.RawMessage `json:"id"`
	}
	if err := json.Unmarshal(line, &req); err != nil {
		return nil
	}
	return req.ID
}
