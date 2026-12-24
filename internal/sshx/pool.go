package sshx

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
)

type Target struct {
	Host                string
	Port                int
	User                string
	PrivateKey          []byte
	ExpectedFingerprint string // empty = TOFU (trust on first use)
	ExpectedKeyType     string
	// Jump, when set, opens the TCP connection through an existing SSH client
	// (ProxyJump / bastion). The pool key includes the jump remote address.
	Jump *ssh.Client
}

type DialResult struct {
	Client      *ssh.Client
	Fingerprint string
	KeyType     string
	IsNewHost   bool
}

type pooledConn struct {
	client      *ssh.Client
	fingerprint string
	keyType     string
}

type Pool struct {
	mu    sync.Mutex
	conns map[string]*pooledConn
}

func NewPool() *Pool {
	return &Pool{conns: make(map[string]*pooledConn)}
}

func (p *Pool) key(t Target) string {
	// Include the credential and pinned host key. The pool is process-wide, so a
	// key of only user@host would hand one team's authenticated session to
	// another team that dials the same address.
	sum := sha256.Sum256(t.PrivateKey)
	cred := base64.RawStdEncoding.EncodeToString(sum[:])
	base := fmt.Sprintf("%q@%q:%d|%s|%s", t.User, t.Host, t.Port, cred, NormalizeFingerprint(t.ExpectedFingerprint))
	if t.Jump == nil {
		return base
	}
	// Key on the jump client identity, not just its remote address: two
	// teams' bastions can share an address (NAT / same host, different
	// credentials), and a pooled target session opened through one team's
	// jump must not be handed to the other.
	return fmt.Sprintf("%p>", t.Jump) + base
}

func FingerprintSHA256(key ssh.PublicKey) string {
	sum := sha256.Sum256(key.Marshal())
	return "SHA256:" + base64.RawStdEncoding.EncodeToString(sum[:])
}

// NormalizeFingerprint accepts the forms users paste from ssh-keygen output:
// optional SHA256: prefix is kept, base64 padding is stripped.
func NormalizeFingerprint(fp string) string {
	fp = strings.TrimSpace(fp)
	fp = strings.TrimRight(fp, "=")
	if fp != "" && !strings.HasPrefix(fp, "SHA256:") {
		fp = "SHA256:" + fp
	}
	return fp
}

func (p *Pool) Dial(t Target) (*DialResult, error) {
	if strings.TrimSpace(t.Host) == "" || strings.TrimSpace(t.User) == "" {
		return nil, fmt.Errorf("ssh host and user are required")
	}
	if t.Port < 1 || t.Port > 65535 {
		return nil, fmt.Errorf("invalid ssh port %d", t.Port)
	}
	t.ExpectedFingerprint = NormalizeFingerprint(t.ExpectedFingerprint)
	k := p.key(t)
	p.mu.Lock()
	if pc, ok := p.conns[k]; ok {
		p.mu.Unlock()
		if keepalive(pc.client) {
			// Return the fingerprint actually seen on this connection, not the
			// caller's expectation: on a TOFU race the expectation is empty and
			// the caller must still pin the real key.
			return &DialResult{Client: pc.client, Fingerprint: pc.fingerprint, KeyType: pc.keyType}, nil
		}
		p.mu.Lock()
		if cur, still := p.conns[k]; still && cur == pc {
			_ = pc.client.Close()
			delete(p.conns, k)
		}
		p.mu.Unlock()
	} else {
		p.mu.Unlock()
	}

	signer, err := ssh.ParsePrivateKey(t.PrivateKey)
	if err != nil {
		return nil, fmt.Errorf("parse private key: %w", err)
	}

	var gotKey ssh.PublicKey
	var isNew bool
	callback := func(hostname string, remote net.Addr, key ssh.PublicKey) error {
		gotKey = key
		fp := FingerprintSHA256(key)
		if t.ExpectedFingerprint == "" {
			isNew = true
			return nil // TOFU
		}
		if fp != t.ExpectedFingerprint {
			return fmt.Errorf("host key mismatch for %s: got %s want %s (possible MITM)", hostname, fp, t.ExpectedFingerprint)
		}
		return nil
	}

	cfg := &ssh.ClientConfig{
		User:            t.User,
		Auth:            []ssh.AuthMethod{ssh.PublicKeys(signer)},
		HostKeyCallback: callback,
		Timeout:         15 * time.Second,
	}
	if t.ExpectedKeyType != "" && t.ExpectedFingerprint != "" {
		// Ask for the pinned key type only; a server with several host keys
		// must not present a different type and look like a MITM.
		cfg.HostKeyAlgorithms = []string{t.ExpectedKeyType}
	}
	addr := net.JoinHostPort(t.Host, fmt.Sprintf("%d", t.Port))
	client, err := dialSSH(t.Jump, addr, cfg)
	if err != nil {
		return nil, fmt.Errorf("ssh dial %s: %w", addr, err)
	}

	fp := ""
	kt := ""
	if gotKey != nil {
		fp = FingerprintSHA256(gotKey)
		kt = gotKey.Type()
	}
	p.mu.Lock()
	if existing, ok := p.conns[k]; ok {
		p.mu.Unlock()
		_ = client.Close()
		return &DialResult{Client: existing.client, Fingerprint: existing.fingerprint, KeyType: existing.keyType, IsNewHost: isNew}, nil
	}
	p.conns[k] = &pooledConn{client: client, fingerprint: fp, keyType: kt}
	p.mu.Unlock()
	return &DialResult{Client: client, Fingerprint: fp, KeyType: kt, IsNewHost: isNew}, nil
}

// keepalive probes a pooled connection with a hard deadline. A half-open TCP
// connection (host rebooted, NAT dropped) must not block a deploy forever.
func keepalive(c *ssh.Client) bool {
	done := make(chan error, 1)
	go func() {
		_, _, err := c.SendRequest("dockfin-keepalive", true, nil)
		done <- err
	}()
	select {
	case err := <-done:
		return err == nil
	case <-time.After(5 * time.Second):
		return false
	}
}

// DialClient is a convenience wrapper returning only the client.
func dialSSH(jump *ssh.Client, addr string, cfg *ssh.ClientConfig) (*ssh.Client, error) {
	if jump == nil {
		return ssh.Dial("tcp", addr, cfg)
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	type dialRes struct {
		conn net.Conn
		err  error
	}
	ch := make(chan dialRes, 1)
	abandoned := make(chan struct{})
	go func() {
		c, err := jump.Dial("tcp", addr)
		select {
		case ch <- dialRes{c, err}:
		case <-abandoned:
			if c != nil {
				_ = c.Close()
			}
		}
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case r := <-ch:
		if r.err != nil {
			return nil, r.err
		}
		// cfg.Timeout is only honoured by ssh.Dial; bound the handshake here.
		_ = r.conn.SetDeadline(time.Now().Add(timeout))
		ncc, chans, reqs, err := ssh.NewClientConn(r.conn, addr, cfg)
		if err != nil {
			_ = r.conn.Close()
			return nil, err
		}
		_ = r.conn.SetDeadline(time.Time{})
		return ssh.NewClient(ncc, chans, reqs), nil
	case <-timer.C:
		close(abandoned)
		return nil, fmt.Errorf("jump tcp dial timed out after %s", timeout)
	}
}

func (p *Pool) DialClient(t Target) (*ssh.Client, error) {
	res, err := p.Dial(t)
	if err != nil {
		return nil, err
	}
	return res.Client, nil
}

func (p *Pool) Close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for k, pc := range p.conns {
		_ = pc.client.Close()
		delete(p.conns, k)
	}
}

// maxRunOutput bounds captured stdout/stderr so a runaway remote command
// (cat of a huge file, verbose build) cannot OOM the control plane.
const maxRunOutput = 32 << 20

type cappedBuffer struct {
	buf       bytes.Buffer
	truncated bool
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	if room := maxRunOutput - c.buf.Len(); room > 0 {
		if len(p) > room {
			c.buf.Write(p[:room])
			c.truncated = true
		} else {
			c.buf.Write(p)
		}
	} else if len(p) > 0 {
		c.truncated = true
	}
	return len(p), nil
}

func (c *cappedBuffer) String() string {
	if c.truncated {
		return c.buf.String() + "\n[dockfin: output truncated at 32MiB]"
	}
	return c.buf.String()
}

func Run(client *ssh.Client, command string) (stdout, stderr string, err error) {
	if client == nil {
		return "", "", fmt.Errorf("ssh client is nil")
	}
	if strings.ContainsRune(command, 0) {
		return "", "", fmt.Errorf("command contains NUL byte")
	}
	session, err := client.NewSession()
	if err != nil {
		return "", "", err
	}
	defer session.Close()
	var outBuf, errBuf cappedBuffer
	session.Stdout = &outBuf
	session.Stderr = &errBuf
	err = session.Run(command)
	return outBuf.String(), errBuf.String(), err
}

// RunWithStdin runs a command feeding data on stdin, so secrets (registry
// passwords) never appear in the remote process list.
func RunWithStdin(client *ssh.Client, command string, data []byte) (stdout, stderr string, err error) {
	if client == nil {
		return "", "", fmt.Errorf("ssh client is nil")
	}
	if strings.ContainsRune(command, 0) {
		return "", "", fmt.Errorf("command contains NUL byte")
	}
	session, err := client.NewSession()
	if err != nil {
		return "", "", err
	}
	defer session.Close()
	stdin, err := session.StdinPipe()
	if err != nil {
		return "", "", err
	}
	var outBuf, errBuf cappedBuffer
	session.Stdout = &outBuf
	session.Stderr = &errBuf
	if err := session.Start(command); err != nil {
		_ = stdin.Close()
		return "", "", err
	}
	_, werr := stdin.Write(data)
	_ = stdin.Close()
	err = session.Wait()
	if werr != nil && err == nil {
		err = werr
	}
	return outBuf.String(), errBuf.String(), err
}

// LineFn receives each stdout/stderr line as it arrives.
type LineFn func(line string)

// RunStreaming runs a remote command and streams combined stdout/stderr lines to onLine.
func RunStreaming(client *ssh.Client, command string, onLine LineFn) error {
	if client == nil {
		return fmt.Errorf("ssh client is nil")
	}
	if strings.ContainsRune(command, 0) {
		return fmt.Errorf("command contains NUL byte")
	}
	session, err := client.NewSession()
	if err != nil {
		return err
	}
	defer session.Close()

	stdout, err := session.StdoutPipe()
	if err != nil {
		return err
	}
	stderr, err := session.StderrPipe()
	if err != nil {
		return err
	}

	if err := session.Start(command); err != nil {
		return err
	}

	var wg sync.WaitGroup
	var lineMu sync.Mutex
	emit := func(line string) {
		if onLine == nil {
			return
		}
		// stdout and stderr scan concurrently; callers append to log buffers
		// that are not safe for concurrent use.
		lineMu.Lock()
		onLine(line)
		lineMu.Unlock()
	}
	scan := func(r io.Reader) {
		defer wg.Done()
		// ReadString with chunking: a line longer than the old 1MiB scanner
		// cap used to stop draining the pipe and deadlock session.Wait.
		br := bufio.NewReaderSize(r, 64*1024)
		var pending strings.Builder
		for {
			chunk, err := br.ReadString('\n')
			pending.WriteString(chunk)
			if strings.HasSuffix(chunk, "\n") || pending.Len() >= 256*1024 {
				emit(strings.TrimRight(pending.String(), "\r\n"))
				pending.Reset()
			}
			if err != nil {
				if pending.Len() > 0 {
					emit(strings.TrimRight(pending.String(), "\r\n"))
				}
				return
			}
		}
	}
	wg.Add(2)
	go scan(stdout)
	go scan(stderr)
	wg.Wait()
	return session.Wait()
}

func RunArgs(client *ssh.Client, argv ...string) (stdout, stderr string, err error) {
	return RunArgsContext(context.Background(), client, argv...)
}

// RunArgsContext runs a remote command and closes the session when ctx is cancelled,
// so a hung docker command cannot outlive the caller.
func RunArgsContext(ctx context.Context, client *ssh.Client, argv ...string) (stdout, stderr string, err error) {
	if len(argv) == 0 {
		return "", "", fmt.Errorf("empty argv")
	}
	if err := ctx.Err(); err != nil {
		return "", "", err
	}
	if client == nil {
		return "", "", fmt.Errorf("ssh client is nil")
	}
	for _, a := range argv {
		if strings.ContainsRune(a, 0) {
			return "", "", fmt.Errorf("argument contains NUL byte")
		}
	}
	session, err := client.NewSession()
	if err != nil {
		return "", "", err
	}
	defer session.Close()
	var outBuf, errBuf cappedBuffer
	session.Stdout = &outBuf
	session.Stderr = &errBuf
	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = session.Close()
		case <-done:
		}
	}()
	parts := make([]string, len(argv))
	for i, a := range argv {
		parts[i] = shellQuote(a)
	}
	err = session.Run(strings.Join(parts, " "))
	close(done)
	if ctx.Err() != nil {
		return outBuf.String(), errBuf.String(), ctx.Err()
	}
	return outBuf.String(), errBuf.String(), err
}

// RunArgsStreaming is RunArgs with live line streaming.
func RunArgsStreaming(client *ssh.Client, onLine LineFn, argv ...string) error {
	if len(argv) == 0 {
		return fmt.Errorf("empty argv")
	}
	for _, a := range argv {
		if strings.ContainsRune(a, 0) {
			return fmt.Errorf("argument contains NUL byte")
		}
	}
	parts := make([]string, len(argv))
	for i, a := range argv {
		parts[i] = shellQuote(a)
	}
	return RunStreaming(client, strings.Join(parts, " "), onLine)
}

// Quote returns a POSIX-safe single argument. GIT_SSH_COMMAND is interpreted
// by a shell, so paths must be quoted even when RunArgs quotes the variable.
func Quote(s string) string { return shellQuote(s) }

func shellQuote(s string) string {
	if s == "" {
		return "''"
	}
	if strings.IndexFunc(s, func(r rune) bool {
		return !(r == '-' || r == '_' || r == '.' || r == '/' || r == ':' ||
			(r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9'))
	}) < 0 {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'"'"'`) + "'"
}

func ValidateDocker(client *ssh.Client) (version string, err error) {
	out, errOut, err := RunArgs(client, "docker", "version", "--format", "{{.Server.Version}}")
	if err != nil {
		return "", fmt.Errorf("docker not available: %v %s", err, strings.TrimSpace(errOut))
	}
	return strings.TrimSpace(out), nil
}

// ValidNetworkName restricts docker network names to Docker's charset so a
// name can never be parsed as a docker flag (e.g. --driver=host).
func ValidNetworkName(name string) bool {
	if name == "" || len(name) > 128 {
		return false
	}
	for i, r := range name {
		ok := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') ||
			r == '_' || r == '.' || r == '-'
		if !ok || (i == 0 && r != '_' && !(r >= 'a' && r <= 'z') && !(r >= 'A' && r <= 'Z') && !(r >= '0' && r <= '9')) {
			return false
		}
	}
	return true
}

// ReservedNetworkName reports Docker's built-in / infrastructure networks.
// A destination or proxy network set to one of these would put tenant
// containers in the host network namespace ("host"), on the default bridge
// with every other unmanaged container ("bridge"), or on swarm plumbing —
// EnsureNetwork must refuse them instead of finding they "already exist".
func ReservedNetworkName(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "host", "bridge", "none", "ingress", "docker_gwbridge", "dockfin-build-net":
		return true
	}
	return false
}

func EnsureNetwork(client *ssh.Client, name string) error {
	if !ValidNetworkName(name) || ReservedNetworkName(name) {
		return fmt.Errorf("invalid docker network name %q", name)
	}
	_, _, err := RunArgs(client, "docker", "network", "inspect", name)
	if err == nil {
		return nil
	}
	_, errOut, err := RunArgs(client, "docker", "network", "create", name)
	if err != nil {
		return fmt.Errorf("create network %s: %v %s", name, err, errOut)
	}
	return nil
}

func EnsureDataDirs(client *ssh.Client) error {
	_, errOut, err := RunArgs(client, "mkdir", "-p",
		"/data/dockfin/applications",
		"/data/dockfin/databases",
		"/data/dockfin/services",
		"/data/dockfin/backups",
		"/data/dockfin/proxy",
	)
	if err != nil {
		return fmt.Errorf("mkdir data dirs: %v %s", err, errOut)
	}
	return nil
}

func TCPReachable(host string, port int, timeout time.Duration) error {
	if port < 1 || port > 65535 {
		return fmt.Errorf("invalid port %d", port)
	}
	conn, err := net.DialTimeout("tcp", net.JoinHostPort(host, fmt.Sprintf("%d", port)), timeout)
	if err != nil {
		return err
	}
	return conn.Close()
}
