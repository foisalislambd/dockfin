package containerfiles

import "testing"

func TestCleanPathDotDotSegmentOnly(t *testing.T) {
	if p, err := CleanPath("/app/file..txt"); err != nil || p != "/app/file..txt" {
		t.Fatalf("%q %v", p, err)
	}
	for _, bad := range []string{"/app/../etc", "/..", "/app/../../etc/passwd"} {
		if _, err := CleanPath(bad); err == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
}

func TestValidContainerNameASCIIOnly(t *testing.T) {
	if ValidContainerName("wéb") {
		t.Fatal("unicode container name accepted")
	}
	if ValidContainerName("_web") {
		t.Fatal("leading underscore accepted")
	}
	if !ValidContainerName("web_1") {
		t.Fatal("valid name rejected")
	}
}

func TestParseStatLinesRejectsForgedEntries(t *testing.T) {
	out := "regular file|12|1700000001|/app/ok\n" +
		"regular file|0|0|relative/path\n" +
		"regular file|NaN|0|/etc/passwd\n" +
		"regular file|-5|0|/etc/shadow\n"
	got := ParseStatLines(out)
	if len(got) != 1 || got[0].Path != "/app/ok" {
		t.Fatalf("%+v", got)
	}
}
