package httpapi

import (
	"encoding/json"
	"testing"
)

func TestValidateComposeDomainsPerUnitPort(t *testing.T) {
	port := 8080
	domains := map[string]composeServiceDomain{
		"web": {Domain: "shop.example.com"},
		"api": {Domain: "api.shop.example.com", Port: &port},
	}
	if msg := validateComposeDomains(domains); msg != "" {
		t.Fatalf("valid domains rejected: %s", msg)
	}
	if agg := aggregateComposeDomains(domains); agg != "api.shop.example.com,shop.example.com" {
		t.Fatalf("aggregate = %q", agg)
	}
	// Round-trip keeps the per-unit port; legacy {domain} still parses.
	raw, _ := json.Marshal(domains)
	parsed := parseComposeDomains(raw)
	if parsed["api"].Port == nil || *parsed["api"].Port != 8080 {
		t.Fatalf("round-trip api = %#v", parsed["api"])
	}
	legacy := parseComposeDomains(json.RawMessage(`{"web":{"domain":"shop.example.com"}}`))
	if legacy["web"].Domain != "shop.example.com" || legacy["web"].Port != nil {
		t.Fatalf("legacy = %#v", legacy["web"])
	}
	bad := 70000
	if msg := validateComposeDomains(map[string]composeServiceDomain{
		"api": {Domain: "api.shop.example.com", Port: &bad},
	}); msg == "" {
		t.Fatal("port 70000 accepted")
	}
	zero := 0
	domains = map[string]composeServiceDomain{"api": {Domain: "a.example.com", Port: &zero}}
	if msg := validateComposeDomains(domains); msg != "" || domains["api"].Port != nil {
		t.Fatalf("port 0 must normalize to unset: msg=%q entry=%#v", msg, domains["api"])
	}
	if msg := validateComposeDomains(map[string]composeServiceDomain{
		"api": {Domain: "a.example.com", Redirect: "sideways"},
	}); msg == "" {
		t.Fatal("invalid redirect accepted")
	}
}
