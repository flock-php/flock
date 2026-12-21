package daemon

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"flock/internal/certs"
)

func TestWriteCABundleKeepsTheBundleWhenTheRootsCameWithAnError(t *testing.T) {
	dir := t.TempDir()
	ca, err := certs.Ensure(filepath.Join(dir, "certs"), "test")
	if err != nil {
		t.Fatal(err)
	}
	bundle := filepath.Join(dir, "cacert.pem")
	unreadable := errors.New("trust settings unreadable")

	// Nothing to keep yet: PHP needs a bundle, so it is written and the error is a warning.
	warning, err := writeCABundle(ca, bundle, []byte("first roots\n"), unreadable)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(warning, unreadable.Error()) {
		t.Errorf("want the error in the warning, got %q", warning)
	}
	first, err := os.ReadFile(bundle)
	if err != nil || !bytes.HasPrefix(first, []byte("first roots\n")) {
		t.Fatalf("want a missing bundle written, got %q (%v)", first, err)
	}

	warning, err = writeCABundle(ca, bundle, []byte("roots that may hold a distrusted one\n"), unreadable)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(warning, unreadable.Error()) {
		t.Errorf("want the error in the warning, got %q", warning)
	}
	if kept, _ := os.ReadFile(bundle); !bytes.Equal(kept, first) {
		t.Errorf("want the bundle kept, got %q", kept)
	}

	warning, err = writeCABundle(ca, bundle, []byte("read roots\n"), nil)
	if err != nil || warning != "" {
		t.Fatalf("want no warning and no error, got %q, %v", warning, err)
	}
	if written, _ := os.ReadFile(bundle); !bytes.HasPrefix(written, []byte("read roots\n")) {
		t.Errorf("want the bundle rewritten from roots that were read, got %q", written)
	}
}
