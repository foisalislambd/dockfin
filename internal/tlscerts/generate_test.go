package tlscerts

import (
	"crypto/x509"
	"encoding/pem"
	"net"
	"testing"
	"time"
)

func TestLeafIsSignedByCA(t *testing.T) {
	ca, err := GenerateCA("Dockfin CA", 10*365*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := GenerateLeaf(ca, "db-1", nil, []net.IP{net.ParseIP("1.2.3.4")}, 365*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	caCert := parseCert(t, ca.CertPEM)
	if !caCert.IsCA {
		t.Fatal("CA bit not set")
	}
	got := parseCert(t, leaf.CertPEM)
	if err := got.CheckSignatureFrom(caCert); err != nil {
		t.Fatal(err)
	}
	if got.Subject.CommonName != "db-1" {
		t.Fatalf("cn %s", got.Subject.CommonName)
	}
	if len(got.DNSNames) != 1 || got.DNSNames[0] != "db-1" {
		t.Fatalf("dns %#v", got.DNSNames)
	}
	if len(got.IPAddresses) != 1 || !got.IPAddresses[0].Equal(net.ParseIP("1.2.3.4")) {
		t.Fatalf("ips %#v", got.IPAddresses)
	}
	if leaf.KeyPEM == "" || leaf.KeyPEM == ca.KeyPEM {
		t.Fatal("leaf key missing or reused the CA key")
	}
	if err := LeafCovers(leaf.CertPEM, ca.CertPEM, []string{"db-1"}, []net.IP{net.ParseIP("1.2.3.4")}); err != nil {
		t.Fatal(err)
	}
	other, err := GenerateCA("Other", 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if err := LeafCovers(leaf.CertPEM, other.CertPEM, []string{"db-1"}, nil); err == nil {
		t.Fatal("leaf signed by another CA was accepted")
	}
	if err := LeafCovers(leaf.CertPEM, ca.CertPEM, []string{"db-1", "dockfin-db-1"}, nil); err == nil {
		t.Fatal("missing DNS SAN was accepted")
	}
	if err := LeafCovers(leaf.CertPEM, ca.CertPEM, []string{"db-1"}, []net.IP{net.ParseIP("9.9.9.9")}); err == nil {
		t.Fatal("missing IP SAN was accepted")
	}
}

func parseCert(t *testing.T, pemText string) *x509.Certificate {
	t.Helper()
	block, _ := pem.Decode([]byte(pemText))
	if block == nil {
		t.Fatal("pem")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	return cert
}

func TestGenerateRejectsBadLifetimeAndClampsLeafToCA(t *testing.T) {
	if _, err := GenerateCA("CA", 0); err == nil {
		t.Fatal("zero-lifetime CA accepted")
	}
	ca, err := GenerateCA("CA", 48*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := GenerateLeaf(ca, "db-1", []string{"DB-1."}, []net.IP{nil, net.ParseIP("1.2.3.4"), net.ParseIP("1.2.3.4")}, 365*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	caCert := parseCert(t, ca.CertPEM)
	leafCert := parseCert(t, leaf.CertPEM)
	if leafCert.NotAfter.After(caCert.NotAfter) {
		t.Fatalf("leaf outlives CA: %v > %v", leafCert.NotAfter, caCert.NotAfter)
	}
	if len(leafCert.IPAddresses) != 1 {
		t.Fatalf("nil/duplicate IPs not cleaned: %v", leafCert.IPAddresses)
	}
	if err := LeafCovers(leaf.CertPEM, ca.CertPEM, []string{"db-1"}, nil); err != nil {
		t.Fatalf("case-insensitive SAN check failed: %v", err)
	}
	// A leaf used as its own CA must be refused.
	if _, err := GenerateLeaf(leaf, "db-2", nil, nil, time.Hour); err == nil {
		t.Fatal("non-CA certificate accepted as CA")
	}
	// Mismatched CA key must be refused.
	other, err := GenerateCA("Other", 48*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := GenerateLeaf(Material{CertPEM: ca.CertPEM, KeyPEM: other.KeyPEM}, "db-2", nil, nil, time.Hour); err == nil {
		t.Fatal("mismatched CA key accepted")
	}
}
