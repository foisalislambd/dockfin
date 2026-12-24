// Package bootstrap registers the install VPS as a deploy server (Coolify-style).
package bootstrap

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
)

const (
	DefaultSSHUser    = "root"
	DefaultSSHPort    = 22
	DefaultServerName = "localhost"
	keyFileName       = "id_ed25519"

	// AuthorizedKeysFileEnv, when set, is the authorized_keys file
	// AuthorizePublicKey appends to instead of ~<sshUser>/.ssh/authorized_keys.
	//
	// The installers set it to /data/ssh/authorized_keys and pre-authorize
	// the seeded bootstrap key in the host's /root/.ssh/authorized_keys
	// themselves (they run as host root). That way the panel container no
	// longer needs the host's /root/.ssh bind-mounted — a panel compromise
	// cannot read the host's other SSH private keys. The panel-side file is
	// the dedupe record of what was authorized; the host file is the one
	// sshd actually reads, written by the installer.
	AuthorizedKeysFileEnv = "DOCKFIN_AUTHORIZED_KEYS_FILE"
)

// DetectPublicIP discovers the VPS public IPv4 via external services, then local interfaces.
func DetectPublicIP() string {
	client := &http.Client{Timeout: 5 * time.Second}
	for _, url := range []string{
		"https://api.ipify.org",
		"https://ifconfig.me/ip",
		"https://icanhazip.com",
	} {
		req, err := http.NewRequest(http.MethodGet, url, nil)
		if err != nil {
			continue
		}
		req.Header.Set("User-Agent", "dockfin-bootstrap/1.0")
		res, err := client.Do(req)
		if err != nil {
			continue
		}
		body, _ := io.ReadAll(io.LimitReader(res.Body, 128))
		_ = res.Body.Close()
		if res.StatusCode != http.StatusOK || len(body) == 0 {
			continue
		}
		ip := strings.TrimSpace(string(body))
		if parsed := net.ParseIP(ip); parsed != nil && parsed.To4() != nil &&
			parsed.IsGlobalUnicast() && !parsed.IsPrivate() {
			return parsed.String()
		}
	}
	// Last resort: first non-loopback IPv4 from host interfaces
	ifaces, err := net.Interfaces()
	if err == nil {
		for _, iface := range ifaces {
			if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
				continue
			}
			addrs, err := iface.Addrs()
			if err != nil {
				continue
			}
			for _, addr := range addrs {
				var ip net.IP
				switch v := addr.(type) {
				case *net.IPNet:
					ip = v.IP
				case *net.IPAddr:
					ip = v.IP
				}
				if ip4 := ip.To4(); ip4 != nil && !ip4.IsLoopback() && !ip4.IsLinkLocalUnicast() {
					return ip4.String()
				}
			}
		}
	}
	return ""
}

// EnsureKeyPair loads or creates an ed25519 key under dataDir/ssh/.
func EnsureKeyPair(dataDir string) (privatePEM, publicAuthorized string, err error) {
	if strings.TrimSpace(dataDir) == "" {
		return "", "", fmt.Errorf("data directory is required")
	}
	dir := filepath.Join(dataDir, "ssh")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", "", err
	}
	// Tighten a pre-existing directory too; MkdirAll keeps old permissions.
	_ = os.Chmod(dir, 0o700) // #nosec G302 -- SSH key directory, not a file: 0700 is required for traversal
	privPath := filepath.Join(dir, keyFileName)
	pubPath := privPath + ".pub"

	if fi, err := os.Lstat(privPath); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		return "", "", fmt.Errorf("bootstrap key path is a symbolic link")
	}
	if fi, err := os.Stat(privPath); err == nil && fi.Size() == 0 {
		// An empty key file (interrupted first write) must fail
		// closed: falling through to O_EXCL create + recursive load
		// recursed forever on the same empty file.
		return "", "", fmt.Errorf("bootstrap key file %s is empty; remove it and restart to generate a new key", privPath)
	}
	if b, err := os.ReadFile(privPath); err == nil && len(b) > 0 {
		signer, err := ssh.ParsePrivateKey(b)
		if err != nil {
			return "", "", fmt.Errorf("parse existing bootstrap key: %w", err)
		}
		_ = os.Chmod(privPath, 0o600)
		return string(b), string(ssh.MarshalAuthorizedKey(signer.PublicKey())), nil
	}

	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return "", "", err
	}
	sshPriv, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		return "", "", err
	}
	// OpenSSH PEM private key
	block, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		return "", "", err
	}
	pemBytes := pem.EncodeToMemory(block)
	pub := string(ssh.MarshalAuthorizedKey(sshPriv.PublicKey()))

	f, err := os.OpenFile(privPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		if os.IsExist(err) {
			// Another goroutine/process won the race; load its key.
			return EnsureKeyPair(dataDir)
		}
		return "", "", err
	}
	if _, err := f.Write(pemBytes); err != nil {
		_ = f.Close()
		return "", "", err
	}
	if err := f.Close(); err != nil {
		return "", "", err
	}
	if fi, err := os.Lstat(pubPath); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		return "", "", fmt.Errorf("bootstrap public key path is a symbolic link")
	}
	if err := os.WriteFile(pubPath, []byte(pub), 0o644); err != nil {
		return "", "", err
	}
	return string(pemBytes), pub, nil
}

// AuthorizePublicKey appends the key to the SSH user's authorized_keys if missing.
func AuthorizePublicKey(sshUser, publicAuthorized string) error {
	publicAuthorized = strings.TrimSpace(publicAuthorized)
	if publicAuthorized == "" {
		return fmt.Errorf("empty public key")
	}
	if strings.ContainsAny(publicAuthorized, "\r\n") {
		return fmt.Errorf("public key must be a single line")
	}
	if _, _, _, _, err := ssh.ParseAuthorizedKey([]byte(publicAuthorized)); err != nil {
		return fmt.Errorf("invalid public key: %w", err)
	}
	// Reject authorized_keys options (command=, from=, ...) smuggled before the key type.
	if first := strings.Fields(publicAuthorized)[0]; !strings.HasPrefix(first, "ssh-") &&
		!strings.HasPrefix(first, "ecdsa-") && !strings.HasPrefix(first, "sk-") {
		return fmt.Errorf("public key options are not allowed")
	}
	authPath, err := authorizedKeysPath(sshUser)
	if err != nil {
		return err
	}
	return appendAuthorizedKey(authPath, publicAuthorized)
}

// authorizedKeysPath resolves where AuthorizePublicKey writes: the explicit
// DOCKFIN_AUTHORIZED_KEYS_FILE when set (installer-managed installs, panel
// has no host .ssh mount), otherwise the SSH user's ~/.ssh/authorized_keys
// (legacy installs that still bind-mount the host directory).
func authorizedKeysPath(sshUser string) (string, error) {
	if p := strings.TrimSpace(os.Getenv(AuthorizedKeysFileEnv)); p != "" {
		if !filepath.IsAbs(p) {
			return "", fmt.Errorf("%s must be an absolute path", AuthorizedKeysFileEnv)
		}
		return filepath.Clean(p), nil
	}
	home, err := homeDirFor(sshUser)
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".ssh", "authorized_keys"), nil
}

func appendAuthorizedKey(authPath, publicAuthorized string) error {
	sshDir := filepath.Dir(authPath)
	if err := os.MkdirAll(sshDir, 0o700); err != nil {
		return fmt.Errorf("create %s: %w (panel has no host .ssh mount; re-run the installer or set %s)", sshDir, err, AuthorizedKeysFileEnv)
	}
	_ = os.Chmod(sshDir, 0o700) // #nosec G302 -- .ssh directory, not a file: sshd requires 0700
	if fi, err := os.Lstat(authPath); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("authorized_keys path is a symbolic link")
	}
	existing, _ := os.ReadFile(authPath)
	line := strings.TrimSpace(publicAuthorized)
	want := keyMaterial(line)
	for _, l := range strings.Split(string(existing), "\n") {
		if strings.TrimSpace(l) == line || (want != "" && keyMaterial(l) == want) {
			_ = os.Chmod(authPath, 0o600)
			return nil
		}
	}
	f, err := os.OpenFile(authPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("open %s: %w (panel has no host .ssh mount; re-run the installer or set %s)", authPath, err, AuthorizedKeysFileEnv)
	}
	defer f.Close()
	if len(existing) > 0 && !strings.HasSuffix(string(existing), "\n") {
		if _, err := f.WriteString("\n"); err != nil {
			return err
		}
	}
	_, err = f.WriteString(line + "\n")
	return err
}

func homeDirFor(sshUser string) (string, error) {
	if sshUser == "" || sshUser == "root" {
		if u, err := user.Lookup("root"); err == nil && u.HomeDir != "" {
			return u.HomeDir, nil
		}
		return "/root", nil
	}
	u, err := user.Lookup(sshUser)
	if err != nil {
		return "", fmt.Errorf("lookup user %q: %w", sshUser, err)
	}
	return u.HomeDir, nil
}

// ResolvePublicIP returns override if valid, otherwise DetectPublicIP.
func ResolvePublicIP(override string) string {
	override = strings.TrimSpace(override)
	if override != "" {
		if parsed := net.ParseIP(override); parsed != nil && !parsed.IsLoopback() &&
			!parsed.IsUnspecified() && !parsed.IsLinkLocalUnicast() &&
			!parsed.IsLinkLocalMulticast() && !parsed.IsMulticast() {
			return parsed.String()
		}
	}
	return DetectPublicIP()
}

// keyMaterial returns "<algo> <base64>" for an authorized_keys line, or "".
func keyMaterial(line string) string {
	fields := strings.Fields(strings.TrimSpace(line))
	if len(fields) < 2 {
		return ""
	}
	return fields[0] + " " + fields[1]
}
