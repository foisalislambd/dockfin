package deploy

import "testing"

// Custom docker run options are an allowlist: blocklist bypasses that
// docker accepts (positional image swap, -m/-h short forms, --link,
// --cidfile, --group-add, --ip, limit overrides) must all be rejected.
func TestCustomDockerRunOptionsAllowlist(t *testing.T) {
	bad := [][]string{
		{"alpine"},       // positional: becomes the image
		{"--", "alpine"}, // terminator then positional
		{"-m", "0"},      // memory limit override
		{"-h", "victim"}, // hostname
		{"--link", "dockfin-postgres"},
		{"--cidfile", "/data/dockfin/x"},
		{"--group-add", "docker"},
		{"--sysctl", "net.ipv4.ip_forward=1"},
		{"--ip", "172.18.0.2"},
		{"--mac-address", "02:42:ac:12:00:02"},
		{"--log-driver", "syslog"},
		{"--cgroup-parent", "/"},
		{"--memory-swap", "-1"},
		{"--cpuset-cpus", "0-63"},
		{"--oom-kill-disable"},
		{"--pids-limit", "-1"},
		{"--pids-limit", "100000"},
		{"--shm-size", "64g"},
		{"--tmpfs", "/tmp:size=64g"},
		{"--tmpfs", "/"},
		{"--security-opt", "seccomp=unconfined"},
		{"--security-opt", "label=disable"},
		{"--ulimit", "nofile=999999999"},
		{"--cap-drop"}, // missing value
		{"--unknown-flag", "x"},
		{"-v", "/:/host"},
		{"--privileged"},
	}
	for _, opts := range bad {
		if err := validateCustomDockerRunOptions(opts); err == nil {
			t.Errorf("expected rejection: %v", opts)
		}
	}
	good := [][]string{
		{"--cap-drop", "ALL"},
		{"--read-only"},
		{"--tmpfs", "/tmp"},
		{"--tmpfs", "/run:size=64m,nosuid,nodev"},
		{"--user", "1000:1000"},
		{"-u1000"},
		{"--init"},
		{"--security-opt", "no-new-privileges:true"},
		{"--pids-limit", "512"},
		{"--shm-size", "256m"},
		{"--ulimit", "nofile=4096:8192"},
		{"-it"},
		{"--workdir", "/app"},
		{"--stop-signal", "SIGTERM"},
	}
	for _, opts := range good {
		if err := validateCustomDockerRunOptions(opts); err != nil {
			t.Errorf("expected acceptance: %v (%v)", opts, err)
		}
	}
}

func TestContainerNameReserved(t *testing.T) {
	app := netTestApp()
	app.IsConsistentContainerNameEnabled = true
	for _, custom := range []string{"dockfin", "updater", "postgres", "redis", "sentinel", "cloudflared", "svc-abcdef12-web", "env-x", "bk-x", "abcdef12-web"} {
		app.CustomInternalName = custom
		if name := containerNameFor(Request{App: app}); name == "dockfin-"+custom {
			t.Errorf("custom container name %q must not be honoured", custom)
		}
	}
	app.CustomInternalName = "myapp"
	if name := containerNameFor(Request{App: app}); name != "dockfin-myapp" {
		t.Errorf("benign custom name: %q", name)
	}
}
