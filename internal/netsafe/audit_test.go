package netsafe

import "testing"

func TestParseIPLooseInetAtonForms(t *testing.T) {
	cases := map[string]string{
		"2130706433":          "127.0.0.1",
		"0x7f000001":          "127.0.0.1",
		"0177.0.0.1":          "127.0.0.1",
		"127.1":               "127.0.0.1",
		"2852039166":          "169.254.169.254",
		"0xa9fea9fe":          "169.254.169.254",
		"0251.0376.0251.0376": "169.254.169.254",
		"169.254.43518":       "169.254.169.254",
		"0169.254.169.254":    "169.254.169.254",
		"0":                   "0.0.0.0",
		"8.8.8.8":             "8.8.8.8",
	}
	for in, want := range cases {
		ip := ParseIPLoose(in)
		if ip == nil || ip.String() != want {
			t.Fatalf("ParseIPLoose(%q) = %v, want %s", in, ip, want)
		}
	}
	for _, in := range []string{"999.1.1.1", "1.2.3.4.5", "4294967296", "example.com", "0x", ""} {
		if ip := ParseIPLoose(in); ip != nil {
			t.Fatalf("ParseIPLoose(%q) = %v, want nil", in, ip)
		}
	}
	if !LooksLikeIP("999.1.1.1") || LooksLikeIP("example.com") {
		t.Fatal("LooksLikeIP classification wrong")
	}
}

func TestValidateHTTPURLNumericAndMetadataForms(t *testing.T) {
	blocked := []string{
		"http://2130706433/", "http://0x7f000001/", "http://0177.0.0.1/",
		"http://127.1/", "http://2852039166/latest", "http://0xa9fea9fe/",
		"http://0251.0376.0251.0376/", "http://169.254.43518/",
		"http://[::ffff:127.0.0.1]/", "http://[fd00:ec2::254]/",
		"http://100.100.100.200/", "http://100.64.0.1/",
		"http://[64:ff9b::a9fe:a9fe]/", "http://[fe80::1%25eth0]/",
		"http://metadata.google.internal./", "http://999.1.1.1/",
		"https://example.com:99999/", "https://example.com:0/",
		"http://224.0.0.1/", "http://240.0.0.1/", "http://192.0.2.1/",
		"http://198.18.0.1/", "http://255.255.255.255/",
	}
	for _, raw := range blocked {
		if _, err := ValidateHTTPURL(raw, false); err == nil {
			t.Fatalf("accepted %q", raw)
		}
	}
	// Metadata stays blocked even when private destinations are allowed.
	for _, raw := range []string{
		"http://2852039166/", "http://[fd00:ec2::254]/",
		"http://100.100.100.200/", "http://[64:ff9b::a9fe:a9fe]/",
	} {
		if _, err := ValidateHTTPURL(raw, true); err == nil {
			t.Fatalf("accepted metadata %q with allowPrivate", raw)
		}
	}
	if _, err := ValidateHTTPURL("http://100.64.0.1:9000/bucket", true); err != nil {
		t.Fatalf("CGNAT operator network with allowPrivate: %v", err)
	}
	if _, err := ValidateHTTPURL("https://[2606:4700:4700::1111]/", false); err != nil {
		t.Fatalf("public IPv6: %v", err)
	}
}
