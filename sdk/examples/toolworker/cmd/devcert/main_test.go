package main

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"os"
	"path/filepath"
	"testing"
)

func TestDevelopmentIdentitiesHaveSeparateRoles(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "certs")
	if err := provision(dir); err != nil {
		t.Fatal(err)
	}
	caRaw, err := os.ReadFile(filepath.Join(dir, "ca.pem"))
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(caRaw) {
		t.Fatal("invalid CA")
	}
	for _, name := range []string{"app", "worker"} {
		pair, err := tls.LoadX509KeyPair(filepath.Join(dir, name+"-cert.pem"), filepath.Join(dir, name+"-key.pem"))
		if err != nil {
			t.Fatal(err)
		}
		leaf, err := x509.ParseCertificate(pair.Certificate[0])
		if err != nil {
			t.Fatal(err)
		}
		role, wrong := x509.ExtKeyUsageClientAuth, x509.ExtKeyUsageServerAuth
		if name == "worker" {
			role, wrong = wrong, role
		}
		options := x509.VerifyOptions{Roots: roots, KeyUsages: []x509.ExtKeyUsage{role}}
		if name == "worker" {
			options.DNSName = "tool-worker"
		}
		if _, err := leaf.Verify(options); err != nil {
			t.Fatal(err)
		}
		options.KeyUsages = []x509.ExtKeyUsage{wrong}
		if _, err := leaf.Verify(options); err == nil {
			t.Fatalf("%s identity accepted for wrong role", name)
		}
		if len(leaf.URIs) != 1 || leaf.URIs[0].String() != "spiffe://zenloop.local/"+name {
			t.Fatalf("wrong %s identity", name)
		}
		if leaf.IsCA {
			t.Fatal("leaf can issue identities")
		}
	}
	signing, err := os.ReadFile(filepath.Join(dir, "ca-key.pem"))
	if err != nil {
		t.Fatal(err)
	}
	block, _ := pem.Decode(signing)
	if block == nil {
		t.Fatal("invalid CA private key")
	}
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0700 {
		t.Fatalf("certificate directory permissions: %v", info.Mode())
	}
	if err := provision(dir); err == nil {
		t.Fatal("existing certificates silently overwritten")
	}
}
