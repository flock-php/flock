package certs

import (
	"crypto/x509"
	"os"
	"path/filepath"
	"testing"
)

func verify(t *testing.T, ca *CA, certPath, host string) error {
	t.Helper()

	leaf, err := readCert(certPath)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(ca.cert)

	_, err = leaf.Verify(x509.VerifyOptions{DNSName: host, Roots: pool})
	return err
}

func TestIssuesSiteCertsValidForDomainAndSubdomains(t *testing.T) {
	ca, err := Ensure(t.TempDir(), "test")
	if err != nil {
		t.Fatal(err)
	}

	certPath, _, err := ca.SiteCert("watchtower.test")
	if err != nil {
		t.Fatal(err)
	}

	// localhost too: the project's Vite dev server is handed the certificate.
	for _, host := range []string{"watchtower.test", "api.watchtower.test", "localhost"} {
		if err := verify(t, ca, certPath, host); err != nil {
			t.Fatalf("%s: %v", host, err)
		}
	}
	if err := verify(t, ca, certPath, "other.test"); err == nil {
		t.Fatal("cert must not be valid for other.test")
	}
}

func TestReusesCAAndCurrentCerts(t *testing.T) {
	dir := t.TempDir()
	first, _ := Ensure(dir, "test")
	certPath, _, _ := first.SiteCert("app.test")
	before, _ := os.ReadFile(certPath)

	second, err := Ensure(dir, "test")
	if err != nil || second.Fingerprint() != first.Fingerprint() {
		t.Fatalf("CA was not reused: %v", err)
	}

	_, _, _ = second.SiteCert("app.test")
	after, _ := os.ReadFile(certPath)
	if string(before) != string(after) {
		t.Fatal("current certificate was reissued")
	}
}

func TestRootIsNameConstrainedToTheTLD(t *testing.T) {
	ca, _ := Ensure(t.TempDir(), "test")

	// Issuing outside the constraint succeeds at signing time, but no verifier accepts it.
	certPath, _, err := ca.SiteCert("example.com")
	if err != nil {
		t.Fatal(err)
	}
	if err := verify(t, ca, certPath, "example.com"); err == nil {
		t.Fatal("name constraint not enforced")
	}
}

func TestWriteBundleReplacesTheFileInOneStep(t *testing.T) {
	dir := t.TempDir()
	ca, err := Ensure(filepath.Join(dir, "ca"), "test")
	if err != nil {
		t.Fatal(err)
	}
	root, err := os.ReadFile(ca.CertPath())
	if err != nil {
		t.Fatal(err)
	}
	bundles := filepath.Join(dir, "bundles")
	if err := os.Mkdir(bundles, 0o755); err != nil {
		t.Fatal(err)
	}
	bundle := filepath.Join(bundles, "cacert.pem")

	for _, system := range []string{"first roots\n", "second roots\n"} {
		if err := ca.WriteBundle(bundle, []byte(system)); err != nil {
			t.Fatal(err)
		}
		if got, _ := os.ReadFile(bundle); string(got) != system+string(root) {
			t.Errorf("want %q and the Flock root, got %q", system, got)
		}
	}
	if entries, _ := os.ReadDir(bundles); len(entries) != 1 {
		t.Errorf("want the bundle alone in its directory, got %d entries", len(entries))
	}
}

func TestWriteBundleThatFailsLeavesNothingBehind(t *testing.T) {
	dir := t.TempDir()
	ca, err := Ensure(filepath.Join(dir, "ca"), "test")
	if err != nil {
		t.Fatal(err)
	}
	bundles := filepath.Join(dir, "bundles")
	// A directory that isn't empty can't be replaced by a file.
	bundle := filepath.Join(bundles, "cacert.pem")
	if err := os.MkdirAll(filepath.Join(bundle, "in the way"), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := ca.WriteBundle(bundle, []byte("roots\n")); err == nil {
		t.Fatal("want an error when the bundle can't be put in place")
	}

	if entries, _ := os.ReadDir(bundles); len(entries) != 1 {
		t.Errorf("want no temporary file left, got %d entries", len(entries))
	}
}
