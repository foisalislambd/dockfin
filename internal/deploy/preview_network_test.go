package deploy

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
)

const testPreviewNet = "dockfin-preview-aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee-pr-7"

func previewReq(mutate func(*Request)) Request {
	req := netTestReq(netTestApp())
	req.PullRequestID = 7
	req.PreviewFQDN = "7.web.example.com"
	if mutate != nil {
		mutate(&req)
	}
	return req
}

func TestDeployInternalNetworkMatrix(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*Request)
		want   string
	}{
		{"production uses environment network", func(r *Request) { r.PullRequestID = 0 }, testEnvNet},
		{"preview isolated by default", nil, testPreviewNet},
		{"preview opt-in joins production", func(r *Request) {
			r.App.PreviewCanAccessProductionNetwork = true
		}, testEnvNet},
		{"public/fork preview never joins production even with opt-in", func(r *Request) {
			r.App.PreviewCanAccessProductionNetwork = true
			r.App.IsPRDeploymentsPublicEnabled = true
		}, testPreviewNet},
		{"public preview isolated without opt-in", func(r *Request) {
			r.App.IsPRDeploymentsPublicEnabled = true
		}, testPreviewNet},
		{"preview without environment id still isolated", func(r *Request) {
			r.App.EnvironmentID = uuid.Nil
		}, testPreviewNet},
		{"production without environment id legacy", func(r *Request) {
			r.PullRequestID = 0
			r.App.EnvironmentID = uuid.Nil
		}, ""},
		{"opt-in preview without environment id legacy shared", func(r *Request) {
			r.App.EnvironmentID = uuid.Nil
			r.App.PreviewCanAccessProductionNetwork = true
		}, ""},
	}
	for _, tc := range cases {
		if got := deployInternalNetwork(previewReq(tc.mutate)); got != tc.want {
			t.Errorf("%s: got %q want %q", tc.name, got, tc.want)
		}
	}
}

func TestPreviewDockerRunArgsIsolated(t *testing.T) {
	p := &Pipeline{}
	args, _, err := p.dockerRunBaseArgs(context.Background(), nil, previewReq(nil))
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(args, " ")
	if !strings.Contains(joined, "--network "+testPreviewNet) {
		t.Fatalf("preview must be created on its isolated network: %s", joined)
	}
	if strings.Contains(joined, testEnvNet) {
		t.Fatalf("preview must not reference the production environment network: %s", joined)
	}
	// Custom run options cannot smuggle another network in (allowlist).
	app := netTestApp()
	app.CustomDockerRunOptions = "--network " + testEnvNet
	if _, _, err := p.dockerRunBaseArgs(context.Background(), nil, previewReq(func(r *Request) { r.App = app })); err == nil {
		t.Fatal("custom --network option must be rejected")
	}
}

func TestPreviewSharedConnectAndSwarm(t *testing.T) {
	// Exposed preview: created on preview network, then connected to the
	// shared ingress network so the proxy can route its FQDN.
	got := strings.Join(sharedNetworkConnectArgs(previewReq(nil), "dockfin-web-pr-7"), " ")
	if got != "docker network connect dockfin dockfin-web-pr-7" {
		t.Fatalf("preview shared connect args: %q", got)
	}
	// Non-exposed preview stays preview-network only.
	if args := sharedNetworkConnectArgs(previewReq(func(r *Request) { r.PreviewFQDN = "" }), "c"); args != nil {
		t.Fatalf("non-exposed preview must not join shared, got %v", args)
	}
	// Swarm: preview overlay + shared for exposed; never the env overlay.
	req := previewReq(nil)
	req.Destination.Kind = "swarm"
	joined := strings.Join(swarmNetworkArgs(req), " ")
	if !strings.Contains(joined, testPreviewNet) || !strings.Contains(joined, "--network dockfin") {
		t.Fatalf("swarm preview args: %s", joined)
	}
	if strings.Contains(joined, testEnvNet) {
		t.Fatalf("swarm preview must not join production network: %s", joined)
	}
	// Opt-in trusted preview swarm joins the environment overlay.
	req2 := previewReq(func(r *Request) { r.App.PreviewCanAccessProductionNetwork = true })
	req2.Destination.Kind = "swarm"
	if joined := strings.Join(swarmNetworkArgs(req2), " "); !strings.Contains(joined, testEnvNet) {
		t.Fatalf("opt-in swarm preview args: %s", joined)
	}
}

func TestPreviewRequiresComposePrepare(t *testing.T) {
	if !previewRequiresComposePrepare(previewReq(nil)) {
		t.Fatal("isolated preview must require compose prepare")
	}
	if previewRequiresComposePrepare(previewReq(func(r *Request) {
		r.App.PreviewCanAccessProductionNetwork = true
	})) {
		t.Fatal("opt-in trusted preview may deploy raw compose")
	}
	if !previewRequiresComposePrepare(previewReq(func(r *Request) {
		r.App.PreviewCanAccessProductionNetwork = true
		r.App.IsPRDeploymentsPublicEnabled = true
	})) {
		t.Fatal("public/fork preview must require compose prepare even with opt-in")
	}
	if previewRequiresComposePrepare(previewReq(func(r *Request) { r.PullRequestID = 0 })) {
		t.Fatal("production must not require compose prepare")
	}
}
