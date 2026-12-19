package httpapi

import (
	"testing"

	"github.com/dockfin/dockfin/internal/store"
)

func TestPlanAppNetworkMigration(t *testing.T) {
	envNet := "dockfin-env-11111111-1111-1111-1111-111111111111"
	shared := "dockfin"

	t.Run("legacy shared-only unexposed moves to env net", func(t *testing.T) {
		plan := planAppNetworkMigration("dockfin", []string{shared}, envNet, shared, false)
		if plan.Skip {
			t.Fatal("should migrate")
		}
		if len(plan.Connect) != 1 || plan.Connect[0] != envNet {
			t.Fatalf("connect=%v", plan.Connect)
		}
		if len(plan.Disconnect) != 1 || plan.Disconnect[0] != shared {
			t.Fatalf("disconnect=%v", plan.Disconnect)
		}
	})

	t.Run("legacy exposed keeps shared and adds env net", func(t *testing.T) {
		plan := planAppNetworkMigration("bridge", []string{shared}, envNet, shared, true)
		if len(plan.Connect) != 1 || plan.Connect[0] != envNet {
			t.Fatalf("connect=%v", plan.Connect)
		}
		if len(plan.Disconnect) != 0 {
			t.Fatalf("disconnect=%v", plan.Disconnect)
		}
	})

	t.Run("already isolated is a no-op", func(t *testing.T) {
		plan := planAppNetworkMigration(envNet, []string{envNet, shared}, envNet, shared, true)
		if plan.Skip || len(plan.Connect) != 0 || len(plan.Disconnect) != 0 {
			t.Fatalf("plan=%+v", plan)
		}
	})

	t.Run("custom network is preserved", func(t *testing.T) {
		plan := planAppNetworkMigration("custom-net", []string{"custom-net"}, envNet, shared, false)
		if len(plan.Connect) != 1 || plan.Connect[0] != envNet {
			t.Fatalf("connect=%v", plan.Connect)
		}
		if len(plan.Disconnect) != 0 {
			t.Fatalf("must not disconnect custom network: %v", plan.Disconnect)
		}
	})

	t.Run("host network mode is skipped", func(t *testing.T) {
		plan := planAppNetworkMigration("host", []string{"host"}, envNet, shared, true)
		if !plan.Skip {
			t.Fatalf("host mode must skip: %+v", plan)
		}
	})
}

func TestAppExposedOnStart(t *testing.T) {
	app := &store.Application{FQDN: "app.example.com"}
	if !appExposedOnStart(app, "traefik") {
		t.Fatal("fqdn + traefik should be exposed")
	}
	if appExposedOnStart(app, "none") {
		t.Fatal("proxy none is not exposed")
	}
	if appExposedOnStart(&store.Application{}, "traefik") {
		t.Fatal("empty fqdn is not exposed")
	}
}

func TestParseDockerNetworkInspect(t *testing.T) {
	mode, nets := parseDockerNetworkInspect("dockfin|dockfin custom-net ")
	if mode != "dockfin" {
		t.Fatalf("mode=%q", mode)
	}
	if len(nets) != 2 || nets[0] != "dockfin" || nets[1] != "custom-net" {
		t.Fatalf("nets=%v", nets)
	}
}
