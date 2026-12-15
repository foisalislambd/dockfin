package dns

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPublicRecordSpecialRanges(t *testing.T) {
	for _, ip := range []string{
		"100.64.0.1", "100.100.100.200", "192.0.2.1", "198.51.100.1",
		"203.0.113.1", "198.18.0.1", "240.0.0.1", "2001:db8::1", "fd00:ec2::254",
	} {
		if _, _, ok := PublicRecord(ip); ok {
			t.Fatalf("accepted non-public %s", ip)
		}
	}
}

func TestPublishableHostValidation(t *testing.T) {
	for _, host := range []string{
		"app.example.com:8000", "user@app.example.com", "1.2.3.4",
		"app..example.com", "-app.example.com", "app-.example.com",
		"under_score.example.com", "example", "a_b.example.com",
	} {
		if publishableHost(host) {
			t.Fatalf("accepted host %q", host)
		}
	}
	for _, host := range []string{"app.example.com", "*.app.example.com"} {
		if !publishableHost(host) {
			t.Fatalf("rejected host %q", host)
		}
	}
}

func TestCloudflareErrorRedactsTokenAndBaseChecked(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"success":false,"errors":[{"message":"bad token cf-secret-token"}]}`))
	}))
	defer srv.Close()
	c := &CloudflareClient{Token: "cf-secret-token", Base: srv.URL, HTTP: srv.Client()}
	_, err := c.ListZones()
	if err == nil || strings.Contains(err.Error(), "cf-secret-token") {
		t.Fatalf("token leaked in error: %v", err)
	}
	bad := &CloudflareClient{Token: "t", Base: "https://api.cloudflare.com@evil.example/client/v4"}
	if _, err := bad.ListZones(); err == nil {
		t.Fatal("userinfo base accepted (token would go to evil.example)")
	}
	bad = &CloudflareClient{Token: "t", Base: "http://api.cloudflare.com/client/v4"}
	if _, err := bad.ListZones(); err == nil {
		t.Fatal("plain http base accepted")
	}
}

func TestCloudflareZoneAndRecordExactMatch(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "/dns_records"):
			_, _ = w.Write([]byte(`{"success":true,"result":[
				{"id":"other","type":"A","name":"other.example.com","content":"9.9.9.9"},
				{"id":"mine","type":"A","name":"app.example.com","content":"1.2.3.4"}]}`))
		default:
			_, _ = w.Write([]byte(`{"success":true,"result":[{"id":"z-other","name":"other.example.com"}]}`))
		}
	}))
	defer srv.Close()
	c := &CloudflareClient{Token: "t", Base: srv.URL, HTTP: srv.Client()}
	if _, err := c.zoneID("example.com"); err == nil {
		t.Fatal("mismatched single zone result accepted")
	}
	id, err := c.findA("zid", "app.example.com")
	if err != nil || id != "mine" {
		t.Fatalf("findA = %q %v, want exact match mine", id, err)
	}
}

func TestListAddressRecordsPagination(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		page := r.URL.Query().Get("page")
		_, _ = fmt.Fprintf(w, `{"success":true,"result":[{"id":"r%s","type":"A","name":"app.example.com","content":"1.2.3.%s"}],"result_info":{"page":%s,"total_pages":2}}`, page, page, page)
	}))
	defer srv.Close()
	c := &CloudflareClient{Token: "t", Base: srv.URL, HTTP: srv.Client()}
	recs, err := c.ListAddressRecords("zid", "app.example.com")
	if err != nil || len(recs) != 2 {
		t.Fatalf("recs=%v err=%v", recs, err)
	}
}

func TestCreateRecordValidation(t *testing.T) {
	c := NewCloudflare("t")
	for _, rec := range []RemoteRecord{
		{Type: "TXT", Name: "app.example.com", Content: "v"},
		{Type: "A", Name: "app.example.com", Content: "not-an-ip"},
		{Type: "A", Name: "bad host", Content: "1.2.3.4"},
		{Type: "AAAA", Name: "app.example.com", Content: "1.2.3.4"},
		{Type: "CNAME", Name: "app.example.com", Content: "1.2.3.4"},
	} {
		if _, err := c.CreateRecord("zid", rec); err == nil {
			t.Fatalf("accepted record %+v", rec)
		}
	}
	if err := c.UpdateContent("zid", "rid", "1.2.3.4\r\nInjected: x"); err == nil {
		t.Fatal("accepted CRLF content")
	}
}
