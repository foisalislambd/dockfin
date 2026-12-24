package backup

import (
	"strings"
	"testing"
)

// A raw compose naming another tenant's volume via explicit `name:` /
// external must never become a backup/restore candidate: PrepareCompose
// strips name/external at deploy, so the deployed volume is the
// project-prefixed one.
func TestVolumeCandidatesRejectForeignExplicitName(t *testing.T) {
	project := "dockfin-svc-aaaa1111"
	raw := `
services:
  web:
    image: nginx
    volumes:
      - data:/data
volumes:
  data:
    name: dockfin-svc-bbbb2222_data
    external: true
`
	got := ComposeVolumeCandidates(project, raw)
	for _, v := range got {
		if v == "dockfin-svc-bbbb2222_data" {
			t.Fatalf("foreign volume became candidate: %v", got)
		}
	}
	found := false
	for _, v := range got {
		if v == project+"_data" {
			found = true
		}
	}
	if !found {
		t.Fatalf("project volume missing from candidates: %v", got)
	}
	// Project-prefixed explicit name is honoured.
	raw2 := "services:\n  web:\n    image: nginx\nvolumes:\n  data:\n    name: " + project + "_custom\n"
	got = ComposeVolumeCandidates(project, raw2)
	if len(got) != 1 || got[0] != project+"_custom" {
		t.Fatalf("own explicit name not honoured: %v", got)
	}
}

// Secrets must not appear in any remote command string (host ps / argv).
func TestBackupCommandsCarryNoSecrets(t *testing.T) {
	const pw = "s3cr3t-pw-value"
	cmds := map[string]string{
		"pgdump":    dumpPostgresCmd("c", pw, "/data/dockfin/backups/x.dump"),
		"mysqldump": dumpMySQLCmd("c", pw, "/data/dockfin/backups/x.sql"),
		"redis":     dumpRedisCmd("c", pw, "/data/dockfin/backups/x.rdb"),
		"pgrestore": restorePostgresCmd("c", pw, "/data/dockfin/backups/x.sql"),
	}
	creds := S3Creds{Endpoint: "https://s3.example.com", Bucket: "bkt", AccessKey: "AKIDEXAMPLE", SecretKey: pw}
	up, err := s3UploadCmd("/data/dockfin/backups/x.dump", "backups/x.dump", creds)
	if err != nil {
		t.Fatal(err)
	}
	cmds["s3upload"] = up
	down, err := s3DownloadCmd("backups/x.dump", "/data/dockfin/backups/x.dump", creds)
	if err != nil {
		t.Fatal(err)
	}
	cmds["s3download"] = down
	for name, cmd := range cmds {
		if strings.Contains(cmd, pw) || strings.Contains(cmd, "AKIDEXAMPLE") {
			t.Fatalf("%s command embeds secret: %s", name, cmd)
		}
		if !strings.Contains(cmd, "read -r __df_b64") {
			t.Fatalf("%s command does not read secret from stdin: %s", name, cmd)
		}
	}
}

func TestS3EndpointRevalidatedAtUse(t *testing.T) {
	base := S3Creds{Bucket: "bkt", AccessKey: "ak", SecretKey: "sk"}
	for _, ep := range []string{
		"https://169.254.169.254",
		"https://2852039166",
		"https://[64:ff9b::a9fe:a9fe]",
		"https://user:pass@s3.example.com",
		"https://s3.example.com/?x=1",
		"ftp://s3.example.com",
	} {
		c := base
		c.Endpoint = ep
		if _, err := s3UploadCmd("/data/dockfin/backups/x.dump", "k", c); err == nil {
			t.Errorf("endpoint %q accepted", ep)
		}
	}
	c := base
	c.Endpoint = "http://127.0.0.1:9000" // self-hosted MinIO stays allowed
	if _, err := s3UploadCmd("/data/dockfin/backups/x.dump", "k", c); err != nil {
		t.Errorf("private MinIO endpoint rejected: %v", err)
	}
	c.Endpoint = "https://s3.example.com"
	c.Bucket = "-evil"
	if _, err := s3UploadCmd("/data/dockfin/backups/x.dump", "k", c); err == nil {
		t.Error("dash-prefixed bucket accepted")
	}
}
