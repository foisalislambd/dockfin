package storetests

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dockfin/dockfin/internal/store"
	"github.com/google/uuid"
)

// otherTeam creates a second user+team in the SAME database as w.
func otherTeam(t *testing.T, w *world, email string) (*store.User, *store.Team) {
	t.Helper()
	user, team, err := w.st.CreateUserWithPersonalTeam(t.Context(), email, "Other", "hash")
	if err != nil {
		t.Fatal(err)
	}
	return user, team
}

// Cross-tenant writes: knowing a victim resource ID must not let another
// team plant env vars, scheduled commands, previews, maintenance controls,
// or shared variables into the victim's scope.
func TestCrossTeamWritesRejected(t *testing.T) {
	w := newWorld(t, "victim@example.com", "victim")
	ctx := t.Context()
	st := w.st
	_, attacker := otherTeam(t, w, "attacker@example.com")
	app := w.app(t, "web", "dockerfile")

	if _, err := st.UpsertEnvVar(ctx, attacker.ID, "application", app.ID, store.UpsertEnvVarInput{
		Key: "PWNED", Value: "1", Runtime: true,
	}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("foreign env var upsert: %v", err)
	}
	if _, err := st.CreateScheduledTask(ctx, attacker.ID, "application", app.ID, "evil", "id", "0 * * * *", ""); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("foreign scheduled task: %v", err)
	}
	if _, err := st.CreatePreview(ctx, attacker.ID, app.ID, 1, "x", "b", "x.example"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("foreign preview: %v", err)
	}
	if err := st.UpsertResourceControl(ctx, store.ResourceControl{
		TeamID: attacker.ID, ResourceType: "application", ResourceID: app.ID, MaintenanceEnabled: true,
	}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("foreign resource control: %v", err)
	}
	if _, err := st.UpsertSharedEnv(ctx, attacker.ID, "project", &w.project.ID, "PWNED", "1", false); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("foreign shared env scope: %v", err)
	}
	if _, err := st.CreateApplication(ctx, &store.Application{
		TeamID: attacker.ID, EnvironmentID: w.env.ID, Name: "evil", BuildPack: "dockerfile",
		GitBranch: "main", PortsExposes: "80", BaseDirectory: "/",
	}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("app in foreign environment: %v", err)
	}
	// Victim state untouched.
	vars, err := st.ListEnvVars(ctx, w.team.ID, "application", app.ID, true)
	if err != nil || len(vars) != 0 {
		t.Fatalf("victim env vars: %+v %v", vars, err)
	}
}

// Empty abilities = none (never root); unknown abilities rejected; token
// stops working when the user leaves the team.
func TestApiTokenAbilitiesFailSafe(t *testing.T) {
	w := newWorld(t, "tokens@example.com", "tokens")
	ctx := t.Context()
	st := w.st

	tok, err := st.CreateApiToken(ctx, w.user.ID, w.team.ID, "empty", "plain-empty-token", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(tok.Abilities) != 0 {
		t.Fatalf("empty abilities became %v", tok.Abilities)
	}
	if _, err := st.CreateApiToken(ctx, w.user.ID, w.team.ID, "star", "plain-star-token", []string{"*"}, nil); err == nil {
		t.Fatal("'*' ability accepted for new token")
	}
	if _, err := st.CreateApiToken(ctx, w.user.ID, w.team.ID, "bad", "plain-bad-token", []string{"admin"}, nil); err == nil {
		t.Fatal("unknown ability accepted")
	}

	// Token dies when its user is removed from the team.
	member, _ := otherTeam(t, w, "member@example.com")
	if _, err := st.Pool.Exec(ctx, `INSERT INTO team_members (team_id, user_id, role) VALUES ($1,$2,'member')`, w.team.ID, member.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateApiToken(ctx, member.ID, w.team.ID, "m", "plain-member-token", []string{"read"}, nil); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.GetApiTokenByPlain(ctx, "plain-member-token"); err != nil {
		t.Fatalf("token before removal: %v", err)
	}
	if err := st.RemoveTeamMember(ctx, w.team.ID, member.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.GetApiTokenByPlain(ctx, "plain-member-token"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("token survived team removal: %v", err)
	}
}

// Invitations are hashed at rest, single-use under concurrency, a new
// invite kills the previous link, and wrong-email accept does not burn it.
func TestInvitationHashedAndSingleUse(t *testing.T) {
	w := newWorld(t, "inviter@example.com", "invite")
	ctx := t.Context()
	st := w.st
	invitee, _ := otherTeam(t, w, "invitee@example.com")

	oldToken := "invite-old-" + uuid.NewString()
	if _, err := st.CreateInvitation(ctx, w.team.ID, w.user.ID, invitee.Email, "member", oldToken, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	token := "invite-new-" + uuid.NewString()
	if _, err := st.CreateInvitation(ctx, w.team.ID, w.user.ID, invitee.Email, "member", token, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := st.GetInvitationByToken(ctx, oldToken); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("superseded invite still valid: %v", err)
	}
	var stored string
	if err := st.Pool.QueryRow(ctx, `SELECT token FROM team_invitations WHERE team_id=$1`, w.team.ID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored == token || strings.Contains(stored, token) {
		t.Fatal("invitation token stored in plaintext")
	}
	if _, err := st.AcceptInvitation(ctx, token, invitee.ID, "wrong@example.com"); err == nil {
		t.Fatal("wrong-email accept succeeded")
	}
	// Concurrent accepts: exactly one wins.
	var wg sync.WaitGroup
	results := make(chan error, 4)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := st.AcceptInvitation(ctx, token, invitee.ID, invitee.Email)
			results <- err
		}()
	}
	wg.Wait()
	close(results)
	wins := 0
	for err := range results {
		if err == nil {
			wins++
		}
	}
	if wins != 1 {
		t.Fatalf("concurrent accepts won %d times", wins)
	}
}

// One recovery code, many concurrent consumers: exactly one succeeds.
func TestRecoveryCodeConcurrentSingleUse(t *testing.T) {
	w := newWorld(t, "recovery@example.com", "recovery")
	ctx := t.Context()
	st := w.st
	if err := st.SetUserTOTPSecret(ctx, w.user.ID, "JBSWY3DPEHPK3PXP"); err != nil {
		t.Fatal(err)
	}
	if err := st.EnableUserTOTP(ctx, w.user.ID, []string{"CODE-ONE", "CODE-TWO"}); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	results := make(chan bool, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ok, err := st.ConsumeRecoveryCode(ctx, w.user.ID, "code-one")
			results <- err == nil && ok
		}()
	}
	wg.Wait()
	close(results)
	wins := 0
	for ok := range results {
		if ok {
			wins++
		}
	}
	if wins != 1 {
		t.Fatalf("recovery code consumed %d times", wins)
	}
}

// A new password-reset link invalidates previous ones.
func TestPasswordResetSupersedesPrevious(t *testing.T) {
	w := newWorld(t, "reset@example.com", "reset")
	ctx := t.Context()
	st := w.st
	if err := st.CreatePasswordResetToken(ctx, w.user.Email, "reset-token-old", time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := st.CreatePasswordResetToken(ctx, w.user.Email, "reset-token-new", time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, err := st.ConsumePasswordResetToken(ctx, "reset-token-old"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("old reset token still valid: %v", err)
	}
	if _, err := st.ConsumePasswordResetToken(ctx, "reset-token-new"); err != nil {
		t.Fatalf("new reset token: %v", err)
	}
}

// Sentinel/cloudflare/log-drain secrets are encrypted at rest and legacy
// plaintext rows still read back.
func TestServerOpsSecretsEncryptedAtRest(t *testing.T) {
	w := newWorld(t, "ops-secrets@example.com", "ops")
	ctx := t.Context()
	st := w.st
	srv, err := st.CreateServer(ctx, w.team.ID, nil, "edge", "", "203.0.113.10", "root", 22, "traefik")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetServerOpsSettings(ctx, w.team.ID, srv.ID, store.ServerOpsSettings{
		SentinelEnabled: true, SentinelToken: "sentinel-plain",
		CloudflareTunnelEnabled: true, CloudflareTunnelToken: "cf-plain",
		LogDrainEnabled: true, LogDrainType: "http", LogDrainConfig: `{"url":"https://logs.example","token":"drain-plain"}`,
		TrafficIPMode: "full", TrafficRetentionDays: 7, DiskUsageNotificationThreshold: 90,
	}); err != nil {
		t.Fatal(err)
	}
	var rawSentinel, rawCF, rawDrain string
	if err := st.Pool.QueryRow(ctx, `
		SELECT sentinel_token, cloudflare_tunnel_token, log_drain_config
		FROM server_settings WHERE server_id=$1`, srv.ID).Scan(&rawSentinel, &rawCF, &rawDrain); err != nil {
		t.Fatal(err)
	}
	for name, raw := range map[string]string{"sentinel": rawSentinel, "cloudflare": rawCF, "logdrain": rawDrain} {
		if !strings.HasPrefix(raw, "enc:v1:") {
			t.Fatalf("%s secret not encrypted at rest", name)
		}
	}
	if strings.Contains(rawSentinel+rawCF+rawDrain, "plain") {
		t.Fatal("plaintext secret present in server_settings")
	}
	got, err := st.GetServerOpsSettings(ctx, w.team.ID, srv.ID)
	if err != nil || got.SentinelToken != "sentinel-plain" || got.CloudflareTunnelToken != "cf-plain" ||
		!strings.Contains(got.LogDrainConfig, "drain-plain") {
		t.Fatalf("decrypted settings: %+v %v", got, err)
	}
	// Legacy plaintext row still readable.
	if _, err := st.Pool.Exec(ctx, `UPDATE server_settings SET sentinel_token='legacy-plain' WHERE server_id=$1`, srv.ID); err != nil {
		t.Fatal(err)
	}
	got, err = st.GetServerOpsSettings(ctx, w.team.ID, srv.ID)
	if err != nil || got.SentinelToken != "legacy-plain" {
		t.Fatalf("legacy plaintext: %+v %v", got, err)
	}
}

// Duplicate GitHub app_id across teams is rejected (webhook routing key),
// git setup state cannot be rebound, foreign DNS token cannot be used.
func TestGitSourceAndDNSGuards(t *testing.T) {
	w := newWorld(t, "gitguard@example.com", "git")
	ctx := t.Context()
	st := w.st
	_, attacker := otherTeam(t, w, "git-attacker@example.com")

	src, err := st.CreateGitSource(ctx, w.team.ID, "github", "victim-app", "acme", "777001", "cid", "csec", "pkey", "wh", "", "", "git", 22)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateGitSource(ctx, attacker.ID, "github", "evil-app", "evil", "777001", "cid2", "csec2", "pkey2", "wh2", "", "", "git", 22); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("duplicate app_id accepted: %v", err)
	}
	state := "setup-" + uuid.NewString()
	if err := st.SaveGitSetupState(ctx, state, w.team.ID, src.ID, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveGitSetupState(ctx, state, attacker.ID, src.ID, time.Now().Add(time.Hour)); err == nil {
		t.Fatal("setup state rebound to another team")
	}
	teamID, sourceID, err := st.ConsumeGitSetupState(ctx, state)
	if err != nil || teamID != w.team.ID || sourceID != src.ID {
		t.Fatalf("consume state: %s %s %v", teamID, sourceID, err)
	}

	token, err := st.CreateCloudProviderToken(ctx, w.team.ID, "hetzner", "cf", "", encrypt(t, st, "cf-token"))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.ReplaceDNSZones(ctx, attacker.ID, token.ID, nil); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("foreign DNS token used: %v", err)
	}
}

// OAuth identity already bound to another user cannot be silently stolen.
func TestLinkOauthAccountConflict(t *testing.T) {
	w := newWorld(t, "oauth-a@example.com", "oauth")
	ctx := t.Context()
	st := w.st
	other, _ := otherTeam(t, w, "oauth-b@example.com")
	if err := st.LinkOauthAccount(ctx, w.user.ID, "github", "gh-1", w.user.Email); err != nil {
		t.Fatal(err)
	}
	if err := st.LinkOauthAccount(ctx, other.ID, "github", "gh-1", other.Email); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("oauth identity stolen: %v", err)
	}
	linked, err := st.FindOauthAccountUser(ctx, "github", "gh-1")
	if err != nil || linked.ID != w.user.ID {
		t.Fatalf("identity moved: %+v %v", linked, err)
	}
}

// First user is instance admin; later users are not; last admin cannot be
// revoked. Domain claims are globally unique incl. wildcard conflicts.
func TestInstanceAdminAndDomainClaims(t *testing.T) {
	w := newWorld(t, "operator@example.com", "operator")
	ctx := t.Context()
	st := w.st
	if ok, err := st.IsInstanceAdmin(ctx, w.user.ID); err != nil || !ok {
		t.Fatalf("first user must be instance admin: %v %v", ok, err)
	}
	other, otherTeamRow := otherTeam(t, w, "tenant@example.com")
	if ok, err := st.IsInstanceAdmin(ctx, other.ID); err != nil || ok {
		t.Fatalf("second user must not be instance admin: %v %v", ok, err)
	}
	if err := st.SetInstanceAdmin(ctx, w.user.ID, false); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("revoking last instance admin: %v", err)
	}

	// Claims require a real, live resource owned by the claiming team.
	appID := w.app(t, "claimed", "dockerfile").ID
	_, rivalEnv, err := st.CreateProject(ctx, otherTeamRow.ID, "rival", "")
	if err != nil {
		t.Fatal(err)
	}
	rival, err := st.CreateApplication(ctx, &store.Application{
		TeamID: otherTeamRow.ID, EnvironmentID: rivalEnv.ID, Name: "rival", BuildPack: "dockerfile",
		Dockerfile: "FROM nginx:alpine\n", GitBranch: "main", PortsExposes: "80", BaseDirectory: "/",
	})
	if err != nil {
		t.Fatal(err)
	}
	rivalID := rival.ID
	if err := st.ClaimDomains(ctx, otherTeamRow.ID, "application", appID, []string{"stolen.example.com"}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("foreign team claimed for another team's app: %v", err)
	}
	if err := st.ClaimDomains(ctx, w.team.ID, "application", uuid.New(), []string{"ghost.example.com"}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("claim for nonexistent app accepted: %v", err)
	}
	if err := st.ClaimDomains(ctx, w.team.ID, "application", appID, []string{"App.Example.com"}); err != nil {
		t.Fatal(err)
	}
	if err := st.ClaimDomains(ctx, otherTeamRow.ID, "application", rivalID, []string{"app.example.com"}); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("duplicate domain claim accepted: %v", err)
	}
	if err := st.ClaimDomains(ctx, otherTeamRow.ID, "application", rivalID, []string{"*.example.com"}); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("wildcard over claimed host accepted: %v", err)
	}
	// Re-claiming own hosts (update path) is fine; releasing frees them.
	if err := st.ClaimDomains(ctx, w.team.ID, "application", appID, []string{"app.example.com", "www.example.com"}); err != nil {
		t.Fatal(err)
	}
	if err := st.ReleaseDomainClaims(ctx, "application", appID); err != nil {
		t.Fatal(err)
	}
	if err := st.ClaimDomains(ctx, otherTeamRow.ID, "application", rivalID, []string{"app.example.com"}); err != nil {
		t.Fatalf("claim after release: %v", err)
	}
}
