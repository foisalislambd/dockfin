package httpapi

import (
	"context"
	"fmt"
	"strings"

	"github.com/dockfin/dockfin/internal/sshx"
	"github.com/dockfin/dockfin/internal/store"
	"github.com/google/uuid"
	"golang.org/x/crypto/ssh"
)

// appNetworkMigration is the connect/disconnect plan for one container
// after start/restart. Custom networks are left alone; host/container
// network modes are skipped entirely.
type appNetworkMigration struct {
	Connect    []string
	Disconnect []string
	Skip       bool
}

func skipAppNetworkMode(mode string) bool {
	mode = strings.ToLower(strings.TrimSpace(mode))
	switch {
	case mode == "host", mode == "none":
		return true
	case strings.HasPrefix(mode, "container:"), strings.HasPrefix(mode, "service:"):
		return true
	default:
		return false
	}
}

func appExposedOnStart(app *store.Application, proxyType string) bool {
	if app == nil || strings.TrimSpace(app.FQDN) == "" {
		return false
	}
	return !strings.EqualFold(strings.TrimSpace(proxyType), "none")
}

func planAppNetworkMigration(mode string, current []string, envNet, shared string, exposed bool) appNetworkMigration {
	if skipAppNetworkMode(mode) || envNet == "" {
		return appNetworkMigration{Skip: true}
	}
	has := map[string]bool{}
	for _, n := range current {
		n = strings.TrimSpace(n)
		if n != "" {
			has[n] = true
		}
	}
	var plan appNetworkMigration
	if !has[envNet] {
		plan.Connect = append(plan.Connect, envNet)
	}
	if shared != "" && shared != envNet {
		if exposed && !has[shared] {
			plan.Connect = append(plan.Connect, shared)
		}
		if !exposed && has[shared] {
			plan.Disconnect = append(plan.Disconnect, shared)
		}
	}
	return plan
}

func parseAppNetworkAliases(raw string) []string {
	var aliases []string
	seen := map[string]bool{}
	for _, part := range strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == ' ' || r == ';'
	}) {
		part = strings.ToLower(strings.TrimSpace(part))
		if part == "" || seen[part] {
			continue
		}
		seen[part] = true
		aliases = append(aliases, part)
	}
	return aliases
}

func parseDockerNetworkInspect(out string) (mode string, networks []string) {
	out = strings.TrimSpace(out)
	mode, rest, ok := strings.Cut(out, "|")
	if !ok {
		return strings.TrimSpace(out), nil
	}
	for _, n := range strings.Fields(rest) {
		networks = append(networks, n)
	}
	return strings.TrimSpace(mode), networks
}

func alreadyOnNetwork(errOut string) bool {
	s := strings.ToLower(errOut)
	return strings.Contains(s, "already exists") || strings.Contains(s, "already connected")
}

func (a *API) migrateApplicationNetworks(ctx context.Context, teamID uuid.UUID, app *store.Application, dest *store.Destination, client *ssh.Client) error {
	if app == nil || dest == nil || client == nil {
		return nil
	}
	if app.BuildPack == "dockercompose" && !app.ComposePrepare {
		return nil
	}
	envNet := environmentNetworkName(app.EnvironmentID)
	if envNet == "" {
		return nil
	}
	proxyType := ""
	if a.Store != nil {
		if srv, err := a.Store.GetServer(ctx, teamID, dest.ServerID); err == nil && srv != nil {
			proxyType = srv.ProxyType
		}
	}
	exposed := appExposedOnStart(app, proxyType)
	shared := strings.TrimSpace(dest.Network)
	if shared == "" {
		shared = "dockfin"
	}
	names, err := applicationPowerContainerNames(client, app)
	if err != nil {
		return err
	}
	aliases := parseAppNetworkAliases(app.CustomNetworkAliases)
	for _, name := range names {
		if err := migrateOneContainerNetwork(ctx, client, name, envNet, shared, exposed, aliases); err != nil {
			return err
		}
	}
	return nil
}

func applicationPowerContainerNames(client *ssh.Client, app *store.Application) ([]string, error) {
	if app.BuildPack == "dockercompose" {
		project := "dockfin-" + app.ID.String()[:8]
		out, errOut, err := sshx.RunArgs(client, "docker", "ps", "-a", "--filter", "label=com.docker.compose.project="+project, "--format", "{{.Names}}")
		if err != nil {
			return nil, fmt.Errorf("list compose containers: %v %s", err, strings.TrimSpace(errOut))
		}
		return composeContainerNames(out), nil
	}
	return []string{"dockfin-" + app.ID.String()}, nil
}

func migrateOneContainerNetwork(ctx context.Context, client *ssh.Client, name, envNet, shared string, exposed bool, aliases []string) error {
	out, errOut, err := sshx.RunArgsContext(ctx, client, "docker", "inspect", "-f",
		"{{.HostConfig.NetworkMode}}|{{range $k, $_ := .NetworkSettings.Networks}}{{$k}} {{end}}", name)
	if err != nil {
		return fmt.Errorf("inspect %s networks: %v %s", name, err, strings.TrimSpace(errOut))
	}
	mode, current := parseDockerNetworkInspect(out)
	plan := planAppNetworkMigration(mode, current, envNet, shared, exposed)
	if plan.Skip {
		return nil
	}
	for _, netName := range plan.Connect {
		args := []string{"docker", "network", "connect"}
		if netName == envNet {
			for _, alias := range aliases {
				args = append(args, "--alias", alias)
			}
		}
		args = append(args, netName, name)
		_, errOut, err := sshx.RunArgsContext(ctx, client, args...)
		if err != nil && !alreadyOnNetwork(errOut) {
			return fmt.Errorf("connect %s to %s: %v %s", name, netName, err, strings.TrimSpace(errOut))
		}
	}
	for _, netName := range plan.Disconnect {
		_, errOut, err := sshx.RunArgsContext(ctx, client, "docker", "network", "disconnect", netName, name)
		if err != nil && !strings.Contains(strings.ToLower(errOut), "is not connected") {
			return fmt.Errorf("disconnect %s from %s: %v %s", name, netName, err, strings.TrimSpace(errOut))
		}
	}
	return nil
}
