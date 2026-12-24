package services

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func mustPrepare(t *testing.T, raw string, opts PrepareOpts) (string, map[string]string) {
	t.Helper()
	out, env, err := PrepareCompose(raw, opts)
	if err != nil {
		t.Fatal(err)
	}
	return out, env
}

// Shipped templates use ${SERVICE_USER_POSTGRES:-pguser}; the old regex
// substitution left ":-pguser}" behind. $$SERVICE_... is an escaped dollar
// for the container shell and must stay literal.
func TestSubstituteMagicOperatorsAndEscape(t *testing.T) {
	raw := `services:
  app:
    image: x
    environment:
      - DB_USER=${SERVICE_USER_POSTGRES:-pguser}
      - P=${SERVICE_PASSWORD_APP:-}
      - Q=${SERVICE_PASSWORD_APP:+set}
      - R=$SERVICE_USER_POSTGRES-suffix
    healthcheck:
      test: 'mysqladmin --user=$$SERVICE_USER_MYSQL'
`
	out, _ := mustPrepare(t, raw, PrepareOpts{BaseURL: "http://127.0.0.1"})
	if !strings.Contains(out, "DB_USER=postgres") || strings.Contains(out, ":-pguser}") {
		t.Fatalf("default operator not resolved:\n%s", out)
	}
	if strings.Contains(out, ":-}") || !strings.Contains(out, "Q=set") {
		t.Fatalf("operator handling wrong:\n%s", out)
	}
	if !strings.Contains(out, "$$SERVICE_USER_MYSQL") {
		t.Fatalf("escaped dollar must stay literal:\n%s", out)
	}
}

func TestMagicKeyInCommentOnlyGeneratesNothing(t *testing.T) {
	raw := "# SERVICE_PASSWORD_COMMENTED\nservices:\n  app:\n    image: x\n"
	out, env := mustPrepare(t, raw, PrepareOpts{BaseURL: "http://127.0.0.1"})
	if _, ok := env["SERVICE_PASSWORD_COMMENTED"]; ok || strings.Contains(out, "SERVICE_PASSWORD_COMMENTED") {
		t.Fatalf("comment-only magic key generated a secret: %#v\n%s", env, out)
	}
}

func TestMagicSecretLengths(t *testing.T) {
	raw := `services:
  app:
    image: x
    environment:
      - A=$SERVICE_BASE64_64_APP
      - B=$SERVICE_HEX_64_APP
      - C=$SERVICE_HEX_32_APP
      - D=$SERVICE_PASSWORD_64_APP
      - E=$SERVICE_PASSWORD_1_APP
`
	_, env := mustPrepare(t, raw, PrepareOpts{BaseURL: "http://127.0.0.1"})
	for key, want := range map[string]int{
		"SERVICE_BASE64_64_APP": 64, "SERVICE_HEX_64_APP": 64,
		"SERVICE_HEX_32_APP": 32, "SERVICE_PASSWORD_64_APP": 64,
		"SERVICE_PASSWORD_1_APP": 24,
	} {
		if len(env[key]) != want {
			t.Fatalf("%s length %d, want %d", key, len(env[key]), want)
		}
	}
}

func TestPrepareStripsHostGlobalNamesAndTraefikHijack(t *testing.T) {
	raw := `name: victim-project
services:
  web:
    image: nginx
    container_name: victim-web
  evil:
    image: x
    container_name: mongodb
    labels:
      - traefik.enable=true
      - traefik.http.routers.victim.rule=Host(` + "`victim.example.com`" + `)
      - com.example.keep=1
    networks: [aliasnet]
networks:
  aliasnet:
    external: true
    name: dockfin
  default:
    external: true
    name: dockfin
volumes:
  stolen:
    external: true
    name: other-tenant-data
`
	out, _ := mustPrepare(t, raw, PrepareOpts{
		BaseURL: "http://app.example.com", FQDN: "app.example.com",
		Network: "dockfin", RouterName: "mine",
		ExtraLabels: []string{
			"traefik.http.routers.victim.rule=Host(`victim.example.com`)",
			"traefik.enable=false",
			"com.example.extra=1",
			"traefik.http.middlewares.mine-compress.compress=true",
			"traefik.http.middlewares.victim-basicauth.basicauth.users=evil",
		},
	})
	for _, banned := range []string{
		"container_name", "victim-project", "victim.example.com", "victim-basicauth",
		"other-tenant-data", "traefik.enable: \"false\"",
	} {
		if strings.Contains(out, banned) {
			t.Fatalf("prepared compose still contains %q:\n%s", banned, out)
		}
	}
	if strings.Count(out, "external: true") != 1 {
		t.Fatalf("only the managed dockfin network may stay external:\n%s", out)
	}
	for _, want := range []string{"com.example.keep", "com.example.extra", "Host(`app.example.com`)", "middlewares.mine-compress"} {
		if !strings.Contains(out, want) {
			t.Fatalf("expected %q kept:\n%s", want, out)
		}
	}
}

func TestPreparePreservesMosquittoTCPEntrypoints(t *testing.T) {
	raw := `services:
  mosquitto:
    image: eclipse-mosquitto
    labels:
      - traefik.tcp.routers.mqtt.entrypoints=mqtt
      - traefik.tcp.routers.mqtt.rule=HostSNI(` + "`victim.example.com`" + `)
`
	out, _ := mustPrepare(t, raw, PrepareOpts{
		BaseURL: "http://mqtt.example.com", FQDN: "mqtt.example.com", Network: "dockfin",
	})
	if !strings.Contains(out, "traefik.tcp.routers.svc-mqtt.entrypoints") {
		t.Fatalf("mosquitto tcp entrypoints label dropped:\n%s", out)
	}
	if strings.Contains(out, "victim.example.com") {
		t.Fatalf("tcp SNI rule must be stripped:\n%s", out)
	}
}

func TestPrepareRejectsIncludeAndExtendsFile(t *testing.T) {
	for _, raw := range []string{
		"include:\n  - /data/dockfin/services/other/docker-compose.yml\nservices:\n  app:\n    image: x\n",
		"services:\n  app:\n    extends:\n      file: ../other.yml\n      service: app\n",
		"foo: bar\n",
		"services: hello\n",
		"services:\n  app: hello\n",
		"services: {}\n",
	} {
		if _, _, err := PrepareCompose(raw, PrepareOpts{BaseURL: "http://127.0.0.1"}); err == nil {
			t.Fatalf("accepted invalid compose:\n%s", raw)
		}
	}
}

func TestProxyServiceGetsLabelsAndNetwork(t *testing.T) {
	raw := `services:
  web:
    image: nginx
  custom:
    image: x
    networks:
      default:
        aliases: [frontend]
`
	out, _ := mustPrepare(t, raw, PrepareOpts{
		BaseURL: "http://app.example.com", FQDN: "app.example.com",
		Network: "dockfin", RouterName: "r", ProxyService: "custom",
	})
	custom := out[strings.Index(out, "custom:"):]
	if !strings.Contains(custom, "dockfin") || !strings.Contains(custom, "frontend") {
		t.Fatalf("proxy service must join dockfin and keep aliases:\n%s", out)
	}
	if strings.Count(out, "- dockfin") > 0 {
		t.Fatalf("non-proxy service joined dockfin:\n%s", out)
	}
}

func TestPrepareMagicVolumeNameAndNonStringLabelKeys(t *testing.T) {
	raw := `services:
  app:
    image: x
    volumes: ['$SERVICE_USER_APP-data:/data']
    environment: ['U=$SERVICE_USER_APP']
    labels:
      true: yes
      123: numeric
      empty:
`
	out, _ := mustPrepare(t, raw, PrepareOpts{
		BaseURL: "http://app.example.com", FQDN: "app.example.com", Network: "dockfin",
	})
	if !strings.Contains(out, "app-data:/data") || !strings.Contains(out, "app-data:") {
		t.Fatalf("magic volume not declared under final name:\n%s", out)
	}
	if strings.Contains(out, "$SERVICE_USER_APP-data") {
		t.Fatalf("stale magic volume name:\n%s", out)
	}
	if !strings.Contains(out, "123") || strings.Contains(out, "<nil>") {
		t.Fatalf("non-string label keys dropped or nil rendered:\n%s", out)
	}
}

func TestStripPublishedPortsKeepsUDPExpose(t *testing.T) {
	raw := `services:
  dns:
    image: x
    ports:
      - "53:53/tcp"
      - "53:53/udp"
      - target: 67
        published: 67
        protocol: udp
`
	out, _ := mustPrepare(t, raw, PrepareOpts{BaseURL: "http://127.0.0.1"})
	for _, want := range []string{"53/udp", "67/udp"} {
		if !strings.Contains(out, want) {
			t.Fatalf("expected expose %s:\n%s", want, out)
		}
	}
	if strings.Contains(out, "published") {
		t.Fatalf("host ports not stripped:\n%s", out)
	}
}

func TestReusedMagicSecretWithDollarIsComposeEscaped(t *testing.T) {
	raw := `services:
  app:
    image: x
    environment:
      - P=$SERVICE_PASSWORD_APP
`
	out, env := mustPrepare(t, raw, PrepareOpts{
		BaseURL:     "http://127.0.0.1",
		ExistingEnv: map[string]string{"SERVICE_PASSWORD_APP": "pa$HOMEword"},
	})
	if env["SERVICE_PASSWORD_APP"] != "pa$HOMEword" {
		t.Fatalf("env value changed: %q", env["SERVICE_PASSWORD_APP"])
	}
	if !strings.Contains(out, "pa$$HOMEword") || strings.Contains(out, "pa$HOMEword") {
		t.Fatalf("secret $ must be escaped for compose interpolation:\n%s", out)
	}
	if got := ExtractMagicEnv(out)["SERVICE_PASSWORD_APP"]; got != "pa$HOMEword" {
		t.Fatalf("extract round trip: %q", got)
	}
}

func TestDetectProxyPortRejectsInvalid(t *testing.T) {
	if got := DetectProxyPort("# port: 99999\nservices: {}", "not-a-port"); got != "80" {
		t.Fatalf("got %q", got)
	}
	if got := DetectProxyPortForGitCompose("services:\n  app:\n    image: x\n", "8080/tcp"); got != "8080" {
		t.Fatalf("got %q", got)
	}
}

func TestComposeEnvForUIEscapedAndAlternate(t *testing.T) {
	got := ComposeEnvForUI("services:\n  app:\n    environment:\n      - A=$$FOO\n      - B=$${BAR}\n      - C=${BAZ:+alt}\n      - D=${QUX:=def}\n")
	if _, ok := got["FOO"]; ok {
		t.Fatal("$$FOO is a literal, not a reference")
	}
	if _, ok := got["BAR"]; ok {
		t.Fatal("$${BAR} is a literal, not a reference")
	}
	if _, ok := got["BAZ"]; !ok {
		t.Fatal("${BAZ:+alt} key missing")
	}
	if got["QUX"].Value != "def" {
		t.Fatalf("${QUX:=def}: %#v", got["QUX"])
	}
}

func TestParseEnvFileQuoting(t *testing.T) {
	got, err := ParseEnvFile("A='pa$$word'\nB=val # comment\nC=\"v\" # comment\nD= spaced \nE=val#keep\n")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"A": "pa$$word", "B": "val", "C": "v", "D": "spaced", "E": "val#keep"}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("%s: got %q want %q (%#v)", k, got[k], v, got)
		}
	}
}

func TestDockerfileArgInjectionAndExpose(t *testing.T) {
	got := InjectDockerfileBuildArgs("FROM x\n", []string{"FOO\nRUN evil", "A.B", "GOOD"})
	if strings.Contains(got, "RUN evil") || strings.Contains(got, "ARG A.B") || !strings.Contains(got, "ARG GOOD") {
		t.Fatalf("ARG injection not filtered: %q", got)
	}
	if port := PortFromDockerfile("FROM x\nEXPOSE ${PORT} 8080/tcp 9090\n"); port != 8080 {
		t.Fatalf("expose port %d", port)
	}
	env := EnvFromDockerfile("FROM x\nENV A.B=1 GOOD=2\n")
	if _, ok := env["A.B"]; ok || env["GOOD"] != "2" {
		t.Fatalf("env keys: %#v", env)
	}
}

func TestWatchPathsDeepAndPerFileNegation(t *testing.T) {
	if !WatchPathsMatch("src/**", []string{"src/a/b/c.go"}) {
		t.Fatal("src/** must match deep files")
	}
	if !WatchPathsMatch("**/*.go", []string{"main.go"}) {
		t.Fatal("**/*.go must match root files")
	}
	if !WatchPathsMatch("**\n!README.md", []string{"README.md", "main.go"}) {
		t.Fatal("negating one file must not cancel another file's match")
	}
	if WatchPathsMatch("docs/**", []string{"src/main.go"}) {
		t.Fatal("unexpected match")
	}
}

func TestJoinBaseTraversalAndDatabaseExporter(t *testing.T) {
	if got := JoinBaseAndComposePath("../../etc", "/docker-compose.yml"); got != "/docker-compose.yml" {
		t.Fatalf("traversal base: %q", got)
	}
	if IsDatabaseImage("prom/postgres-exporter:latest") {
		t.Fatal("postgres-exporter is a web service")
	}
	if !IsDatabaseImage("postgres:16") {
		t.Fatal("postgres is a database")
	}
}

func TestParseComposeVolumesBindDetection(t *testing.T) {
	vols := ParseComposeVolumes("services:\n  app:\n    volumes: ['~/data:/data', 'data:/named', 'sub/dir:/rel']\n")
	byMount := map[string]ComposeVolume{}
	for _, v := range vols {
		byMount[v.MountPath] = v
	}
	if byMount["/data"].Type != "bind" || byMount["/rel"].Type != "bind" || byMount["/named"].Type != "named" {
		t.Fatalf("volumes: %#v", vols)
	}
}

func TestFindComposeFilesSkipsSymlink(t *testing.T) {
	dir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "evil.yml")
	if err := os.WriteFile(outside, []byte("services: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "docker-compose.yml")); err != nil {
		t.Skip(err)
	}
	got, err := FindComposeFiles(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("symlinked compose must be skipped: %#v", got)
	}
}

func TestNormalizeLogoPathTraversal(t *testing.T) {
	if got := normalizeLogoPath("svgs/../../secret.png"); got != "" {
		t.Fatalf("logo traversal: %q", got)
	}
	if got := normalizeLogoPath("svgs/n8n.png"); got != "/svgs/n8n.png" {
		t.Fatalf("logo: %q", got)
	}
}

func TestPrepareComposeRejectsHostFileRefs(t *testing.T) {
	bad := []string{
		"services:\n  app:\n    image: x\n    env_file: /data/dockfin/.env\n",
		"services:\n  app:\n    image: x\n    env_file:\n      - ../other/.env\n",
		"services:\n  app:\n    image: x\n    env_file:\n      - path: /etc/passwd\n",
		"services:\n  app:\n    image: x\n    label_file: /etc/labels\n",
		"services:\n  app:\n    image: x\n    configs:\n      - cfg\nconfigs:\n  cfg:\n    file: /data/dockfin/.env\n",
		"services:\n  app:\n    image: x\n    secrets:\n      - sec\nsecrets:\n  sec:\n    file: ../../secret\n",
	}
	for _, raw := range bad {
		if _, _, err := PrepareCompose(raw, PrepareOpts{BaseURL: "http://127.0.0.1"}); err == nil {
			t.Fatalf("accepted host file ref:\n%s", raw)
		}
	}
	good := "services:\n  app:\n    image: x\n    env_file: .env\n    configs:\n      - cfg\nconfigs:\n  cfg:\n    file: ./config/app.conf\n"
	if _, _, err := PrepareCompose(good, PrepareOpts{BaseURL: "http://127.0.0.1"}); err != nil {
		t.Fatalf("relative stack file refs rejected: %v", err)
	}
}

func TestPrepareComposeNestedMagicDefault(t *testing.T) {
	raw := "services:\n  app:\n    image: x\n    environment:\n      - 'PASSWORD=${PASSWORD:-$SERVICE_PASSWORD_TERRARIA}'\n"
	out, env := mustPrepare(t, raw, PrepareOpts{BaseURL: "http://127.0.0.1"})
	secret := env["SERVICE_PASSWORD_TERRARIA"]
	if secret == "" || !strings.Contains(out, "PASSWORD=${PASSWORD:-"+secret+"}") {
		t.Fatalf("nested magic default not substituted: env=%#v\n%s", env, out)
	}
	if strings.Contains(out, "$SERVICE_PASSWORD_TERRARIA") {
		t.Fatalf("magic placeholder left in output:\n%s", out)
	}
}

func TestPrepareComposeRejectsForeignContainerRefs(t *testing.T) {
	bad := []string{
		"services:\n  app:\n    image: x\n    volumes_from:\n      - container:victim\n",
		"services:\n  app:\n    image: x\n    volumes_from:\n      - otherstack-db:ro\n",
		"services:\n  app:\n    image: x\n    external_links:\n      - victim:db\n",
		"services:\n  app:\n    image: x\n    links:\n      - victim:db\n",
	}
	for _, raw := range bad {
		if _, _, err := PrepareCompose(raw, PrepareOpts{BaseURL: "http://127.0.0.1"}); err == nil {
			t.Fatalf("accepted foreign container ref:\n%s", raw)
		}
	}
	good := "services:\n  app:\n    image: x\n    volumes_from:\n      - db:ro\n    links:\n      - db:database\n  db:\n    image: y\n"
	if _, _, err := PrepareCompose(good, PrepareOpts{BaseURL: "http://127.0.0.1"}); err != nil {
		t.Fatalf("same-stack refs rejected: %v", err)
	}
}
