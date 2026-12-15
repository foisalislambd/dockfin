package scheduler

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestMatchesCronSemantics(t *testing.T) {
	// 2026-07-30 is a Thursday.
	thu := time.Date(2026, 7, 30, 12, 5, 0, 0, time.UTC)
	cases := []struct {
		expr string
		want bool
	}{
		{"5 12 1 * 4", true},  // dom OR dow: Thursday matches
		{"5 12 30 * 1", true}, // dom OR dow: 30th matches
		{"5 12 1 * 1", false}, // neither matches
		{"5 12 * * 4", true},
		{"5 12 30 * *", true},
		{"0-10/5 12 * * *", true},  // range step: 0,5,10
		{"1-10/5 12 * * *", false}, // 1,6
		{"5/15 12 * * *", true},    // 5,20,35,50
		{"5 12 * JUL THU", true},   // names
		{"5 12 * jan thu", false},
		{"5 12 * * MON-FRI", true},
		{"5,99 12 * * *", false}, // invalid part poisons expression
		{"99,5 12 * * *", false},
		{"5 12 * * 8", false},
		{"5 12 * * 5-9", false},
		{"5 12 * * 6-5", false}, // reversed range
		{"5 12 * * 5-7", false}, // Fri-Sun, today is Thursday
		{"*/0 12 * * *", false},
		{"5,,6 12 * * *", false},
	}
	for _, c := range cases {
		if got := Matches(c.expr, thu); got != c.want {
			t.Fatalf("%q => %v want %v", c.expr, got, c.want)
		}
	}
	sun := time.Date(2026, 7, 26, 0, 0, 0, 0, time.UTC)
	if !Matches("0 0 * * 5-7", sun) || !Matches("0 0 * * SUN", sun) {
		t.Fatal("Sunday range/name should match")
	}
}

func TestMinuteWaitAligns(t *testing.T) {
	now := time.Date(2026, 7, 30, 12, 5, 30, 0, time.UTC)
	if got := minuteWait(now); got != 30*time.Second {
		t.Fatalf("minuteWait = %v", got)
	}
	onBoundary := time.Date(2026, 7, 30, 12, 5, 0, 0, time.UTC)
	if got := minuteWait(onBoundary); got != time.Minute {
		t.Fatalf("minuteWait boundary = %v", got)
	}
}

func TestParseDiskUsed(t *testing.T) {
	if used, ok := parseDiskUsed("85\n"); !ok || used != 85 {
		t.Fatalf("%d %v", used, ok)
	}
	for _, bad := range []string{"", "abc", "-1", "101"} {
		if _, ok := parseDiskUsed(bad); ok {
			t.Fatalf("accepted %q", bad)
		}
	}
}

func TestRewriteComposeImageOnlyPanel(t *testing.T) {
	in := "services:\n  backup:\n    image: ghcr.io/acme/dockfin-backup:latest\n  other:\n    image: mydockfin:latest\n  panel:\n    image: dockfin:local\n"
	out, changed := rewriteComposeImage(in, "ghcr.io/foisalislambd/dockfin:next")
	if !changed {
		t.Fatal("panel image not rewritten")
	}
	if !strings.Contains(out, "image: ghcr.io/acme/dockfin-backup:latest") ||
		!strings.Contains(out, "image: mydockfin:latest") ||
		!strings.Contains(out, "image: ghcr.io/foisalislambd/dockfin:next") {
		t.Fatalf("wrong images rewritten:\n%s", out)
	}
	if got := updateImageRef("https://docker.io/", "stable"); got != "docker.io/foisalislambd/dockfin:latest" {
		t.Fatalf("registry scheme: %s", got)
	}
}

func TestResolveOwnedContainerCustomFallbackNotOwned(t *testing.T) {
	id := uuid.MustParse("aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee")
	// Custom consistent name: not statically owned, needs label check.
	if name, ok := resolveOwnedContainer("application", id, "", "dockfin-web-app"); ok || name != "dockfin-web-app" {
		t.Fatalf("custom fallback statically owned: %q %v", name, ok)
	}
	if name, ok := resolveOwnedContainer("application", id, "dockfin-web-app", "dockfin-web-app"); ok || name != "dockfin-web-app" {
		t.Fatalf("custom name statically owned: %q %v", name, ok)
	}
	// 8-char prefix of another app is not proof of ownership.
	if _, ok := resolveOwnedContainer("application", id, "dockfin-aaaaaaaa-other", "dockfin-"+id.String()); ok {
		t.Fatal("id8 prefix treated as owned")
	}
	if !reservedTaskContainer("compose-postgres-1") {
		t.Fatal("instance postgres not reserved")
	}
}
