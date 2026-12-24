package httpapi

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestSanitiseUploadFilename(t *testing.T) {
	cases := map[string]string{
		"../../etc/passwd":          "passwd",
		`C:\Users\x\uploads.tar.gz`: "uploads.tar.gz",
		"my dump (1).sql":           "my-dump--1-.sql",
		"..hidden..sql":             "hidden.sql",
		"":                          "",
		"pgdata-backup.tar.gz":      "pgdata-backup.tar.gz",
	}
	for in, want := range cases {
		if got := sanitiseUploadFilename(in); got != want {
			t.Fatalf("sanitiseUploadFilename(%q)=%q want %q", in, got, want)
		}
	}
	long := sanitiseUploadFilename(strings.Repeat("a", 300) + ".tar.gz")
	if len(long) > 120 || !strings.HasSuffix(long, ".tar.gz") {
		t.Fatalf("long name not capped with extension kept: %q", long)
	}
	if !safeBackupFilename(uniqueImportFilename("uploads.tar.gz")) {
		t.Fatal("unique import filename is not a safe backup filename")
	}
}

func TestBackupObjectKeyAndS3TempPath(t *testing.T) {
	id := uuid.MustParse("abcd1234-0000-4000-8000-000000000000")
	if got := backupObjectKey("service", id, "svc-1.tar.gz"); got != "backups/services/"+id.String()+"/svc-1.tar.gz" {
		t.Fatal(got)
	}
	if got := backupObjectKey("application", id, "app-1.tar.gz"); got != "backups/applications/"+id.String()+"/app-1.tar.gz" {
		t.Fatal(got)
	}
	if got := backupObjectKey("database", id, "pg-1.dump"); got != "backups/"+id.String()+"/pg-1.dump" {
		t.Fatal(got)
	}
	// Temp restore path keeps the leaf (extension dispatch) under the
	// backup root.
	p := s3RestoreTempPath("database", id, "pg-1.dump")
	if !strings.HasPrefix(p, "/data/dockfin/backups/.s3-restore-") || !strings.HasSuffix(p, "/pg-1.dump") {
		t.Fatal(p)
	}
}

func TestRestoreFromS3RequiresConfirm(t *testing.T) {
	a := &API{}
	_, _, err := a.downloadBackupFromS3(context.Background(), nil, uuid.New(),
		"service", uuid.New(), restoreFromS3Request{ExecutionID: uuid.NewString(), S3StorageID: uuid.NewString()},
		func(string) string { return "/data/dockfin/backups/x" })
	if err == nil || !strings.Contains(err.Error(), "confirm") {
		t.Fatalf("expected confirm error, got %v", err)
	}
}

func TestParseManualBackupBody(t *testing.T) {
	r := httptest.NewRequest("POST", "/backups", strings.NewReader(`{"s3_storage_ids":["a","b"]}`))
	r.Header.Set("Content-Type", "application/json")
	ids, err := parseManualBackupBody(r)
	if err != nil || len(ids) != 2 {
		t.Fatalf("ids=%v err=%v", ids, err)
	}
	r = httptest.NewRequest("POST", "/backups", nil)
	ids, err = parseManualBackupBody(r)
	if err != nil || len(ids) != 0 {
		t.Fatalf("empty body ids=%v err=%v", ids, err)
	}
}

func TestUploadBoolField(t *testing.T) {
	u := &uploadResult{Fields: map[string]string{"restore": "false", "confirm": "true"}}
	if u.boolField("restore", true) {
		t.Fatal("restore=false parsed as true")
	}
	if !u.boolField("confirm", false) {
		t.Fatal("confirm=true parsed as false")
	}
	if !u.boolField("missing", true) {
		t.Fatal("default not honoured")
	}
}
