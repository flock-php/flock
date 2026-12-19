package certs

import (
	"crypto/tls"
	"crypto/x509"
	"testing"
	"time"
)

func TestLeavesIssueVerifiableCertificatesForDeepNamesAndReuseThem(t *testing.T) {
	ca, err := Ensure(t.TempDir(), "test")
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(ca.cert)
	leaves := NewLeaves()

	for _, name := range []string{"a.b.app.test", "x.y.z.w.app.test", "alias.test"} {
		c, err := leaves.Get(ca, name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.Leaf.Verify(x509.VerifyOptions{DNSName: name, Roots: pool}); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if _, err := c.Leaf.Verify(x509.VerifyOptions{DNSName: "other." + name, Roots: pool}); err == nil {
			t.Errorf("%s: the certificate must cover exactly its name", name)
		}
		again, _ := leaves.Get(ca, name)
		if again != c {
			t.Errorf("%s: want the cached certificate", name)
		}
	}
}

func TestLeavesGetRemovesOutdatedEntries(t *testing.T) {
	ca, err := Ensure(t.TempDir(), "test")
	if err != nil {
		t.Fatal(err)
	}
	leaves := NewLeaves()

	keep, err := leaves.Get(ca, "keep.app.test")
	if err != nil {
		t.Fatal(err)
	}

	// Outdated subdomain leaves, as they accumulate in the cache over time: one
	// already expired, one inside the renewal window, so Get would reuse neither.
	prefix := ca.Fingerprint() + " "
	leaves.certs[prefix+"expired.app.test"] = &tls.Certificate{Leaf: &x509.Certificate{NotAfter: time.Now().Add(-time.Hour)}}
	leaves.certs[prefix+"stale.app.test"] = &tls.Certificate{Leaf: &x509.Certificate{NotAfter: time.Now().Add(time.Hour)}}

	if _, err := leaves.Get(ca, "trigger.app.test"); err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{"expired.app.test", "stale.app.test"} {
		if _, ok := leaves.certs[prefix+name]; ok {
			t.Errorf("%s: outdated leaf was not removed from the cache", name)
		}
	}
	if got, ok := leaves.certs[prefix+"keep.app.test"]; !ok || got != keep {
		t.Error("the still-current leaf was removed or replaced")
	}
	if _, ok := leaves.certs[prefix+"trigger.app.test"]; !ok {
		t.Error("the newly issued leaf was not cached")
	}
}

func TestLeavesForNamesOutsideTheTLDFailVerification(t *testing.T) {
	ca, err := Ensure(t.TempDir(), "test")
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(ca.cert)

	c, err := NewLeaves().Get(ca, "example.com")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Leaf.Verify(x509.VerifyOptions{DNSName: "example.com", Roots: pool}); err == nil {
		t.Fatal("the name-constrained CA must not produce a valid certificate for example.com")
	}
}
