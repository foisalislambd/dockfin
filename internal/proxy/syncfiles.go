package proxy

import (
	"fmt"
	"strings"

	"github.com/dockfin/dockfin/internal/sshx"
	"golang.org/x/crypto/ssh"
)

// SyncMaintenance writes the Traefik maintenance routers and the nginx page.
// An empty config removes them. Traefik watches the dynamic directory, so a
// running proxy picks the change up without a restart.
func SyncMaintenance(client *ssh.Client, network string, cfg MaintenanceConfig) error {
	if client == nil {
		return fmt.Errorf("ssh client required")
	}
	if network == "" {
		network = "dockfin"
	}
	if !ValidDestinationNetwork(network) {
		return fmt.Errorf("invalid docker network %q", network)
	}
	if _, _, err := sshx.RunArgs(client, "mkdir", "-p", "/data/dockfin/proxy/traefik/dynamic", MaintenanceHTMLDir); err != nil {
		return fmt.Errorf("mkdir proxy dir: %w", err)
	}
	if strings.TrimSpace(cfg.TraefikYAML) == "" {
		if _, errOut, err := sshx.RunArgs(client, "rm", "-f", MaintenanceFile); err != nil {
			return fmt.Errorf("remove maintenance file: %v %s", err, strings.TrimSpace(errOut))
		}
		return removeMaintenanceContainer(client)
	}
	if err := sshx.WriteFile(client, MaintenanceFile, []byte(cfg.TraefikYAML)); err != nil {
		return err
	}
	if SwarmManager(client) {
		return syncSwarmMaintenance(client, network, cfg)
	}
	conf := MaintenanceHTMLDir + "/default.conf"
	if err := sshx.WriteFile(client, conf, []byte(cfg.NginxConf)); err != nil {
		return err
	}
	if network == "" {
		network = "dockfin"
	}
	_, _, _ = sshx.RunArgs(client, "docker", "rm", "-f", MaintenanceContainer)
	_, errOut, err := sshx.RunArgs(client,
		"docker", "run", "-d",
		"--name", MaintenanceContainer,
		"--restart", "unless-stopped",
		"--network", network,
		"-v", conf+":/etc/nginx/conf.d/default.conf:ro",
		"nginx:1.27-alpine",
	)
	if err != nil {
		return fmt.Errorf("start maintenance page: %v %s", err, strings.TrimSpace(errOut))
	}
	return nil
}

// SyncEdgeWithHosts writes maintenance and catch-all for Traefik or Caddy.
// Caddy reads /data/dockfin/proxy/caddy/dynamic/Caddyfile. A proxy started
// before that file was mounted needs a restart before Caddy loads it.
func SyncEdgeWithHosts(client *ssh.Client, proxyType, network string, hosts []MaintenanceHost, catchall CatchallConfig) error {
	cfg, err := BuildMaintenanceConfig(hosts)
	if err != nil {
		return err
	}
	if strings.EqualFold(proxyType, "caddy") {
		file, err := BuildCaddyfile(hosts, catchall)
		if err != nil {
			return err
		}
		// A catch-all without a redirect URL proxies to the maintenance
		// container; with no maintenance hosts cfg is empty and the container
		// would be removed, breaking the catch-all. Give it a default page.
		if catchall.Enabled && strings.TrimSpace(catchall.URL) == "" &&
			strings.TrimSpace(cfg.NginxConf) == "" {
			cfg.NginxConf = "server { listen 80 default_server; default_type text/html; return 503 \"<h1>Maintenance</h1>\"; }\n"
		}
		if err := syncMaintenanceContainer(client, network, cfg); err != nil {
			return err
		}
		if _, _, err := sshx.RunArgs(client, "mkdir", "-p", CaddyDynamicDir); err != nil {
			return fmt.Errorf("mkdir caddy dir: %w", err)
		}
		if err := sshx.WriteFile(client, CaddyfilePath, []byte(file)); err != nil {
			return err
		}
		if SwarmManager(client) {
			reloadSwarmCaddy(client)
			return nil
		}
		if _, errOut, err := sshx.RunArgs(client, "docker", "exec", ProxyContainer, "caddy", "reload", "--config", "/etc/caddy/Caddyfile"); err != nil {
			return fmt.Errorf("reload caddy: %v %s", err, strings.TrimSpace(errOut))
		}
		return nil
	}
	if err := SyncMaintenance(client, network, cfg); err != nil {
		return err
	}
	raw, err := BuildCatchallYAML(catchall)
	if err != nil {
		return err
	}
	return SyncCatchall(client, raw)
}

func syncMaintenanceContainer(client *ssh.Client, network string, cfg MaintenanceConfig) error {
	if network == "" {
		network = "dockfin"
	}
	if !ValidDestinationNetwork(network) {
		return fmt.Errorf("invalid docker network %q", network)
	}
	if _, _, err := sshx.RunArgs(client, "mkdir", "-p", MaintenanceHTMLDir); err != nil {
		return fmt.Errorf("mkdir proxy dir: %w", err)
	}
	if SwarmManager(client) {
		return syncSwarmMaintenance(client, network, cfg)
	}
	if strings.TrimSpace(cfg.NginxConf) == "" {
		return removeMaintenanceContainer(client)
	}
	conf := MaintenanceHTMLDir + "/default.conf"
	if err := sshx.WriteFile(client, conf, []byte(cfg.NginxConf)); err != nil {
		return err
	}
	_, _, _ = sshx.RunArgs(client, "docker", "rm", "-f", MaintenanceContainer)
	_, errOut, err := sshx.RunArgs(client,
		"docker", "run", "-d",
		"--name", MaintenanceContainer,
		"--restart", "unless-stopped",
		"--network", network,
		"-v", conf+":/etc/nginx/conf.d/default.conf:ro",
		"nginx:1.27-alpine",
	)
	if err != nil {
		return fmt.Errorf("start maintenance page: %v %s", err, strings.TrimSpace(errOut))
	}
	return nil
}

// SyncCatchall writes or removes the unknown-host Traefik file.
func SyncCatchall(client *ssh.Client, yaml string) error {
	if client == nil {
		return fmt.Errorf("ssh client required")
	}
	if _, _, err := sshx.RunArgs(client, "mkdir", "-p", "/data/dockfin/proxy/traefik/dynamic"); err != nil {
		return fmt.Errorf("mkdir proxy dir: %w", err)
	}
	if strings.TrimSpace(yaml) == "" {
		if _, errOut, err := sshx.RunArgs(client, "rm", "-f", CatchallFile); err != nil {
			return fmt.Errorf("remove catch-all file: %v %s", err, strings.TrimSpace(errOut))
		}
		return nil
	}
	return sshx.WriteFile(client, CatchallFile, []byte(yaml))
}

// removeMaintenanceContainer removes the maintenance container/service,
// tolerating "not there" but surfacing real docker failures instead of
// reporting a sync that left a stale maintenance page serving traffic.
func removeMaintenanceContainer(client *ssh.Client) error {
	var errOut string
	var err error
	if SwarmManager(client) {
		_, errOut, err = sshx.RunArgs(client, "docker", "service", "rm", MaintenanceContainer)
	} else {
		_, errOut, err = sshx.RunArgs(client, "docker", "rm", "-f", MaintenanceContainer)
	}
	if err != nil && !strings.Contains(errOut, "No such") && !strings.Contains(errOut, "not found") {
		return fmt.Errorf("remove maintenance container: %v %s", err, strings.TrimSpace(errOut))
	}
	return nil
}
