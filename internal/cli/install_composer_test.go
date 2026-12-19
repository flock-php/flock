package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"flock/internal/php"
)

// composerTestServer serves a phar and its .sha256sum from one origin, like
// getcomposer.org: the checksum handler decides what (if anything) is published
// for the phar the download handler serves.
func composerTestServer(t *testing.T, phar []byte, checksum http.HandlerFunc) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/composer.phar", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(phar)
	})
	mux.HandleFunc("/composer.phar.sha256sum", checksum)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func serveChecksum(sum string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, "%s  composer.phar\n", sum)
	}
}

func TestEnsureComposerVerifiesChecksum(t *testing.T) {
	phar := []byte("fake composer phar contents")
	sum := sha256.Sum256(phar)
	good := hex.EncodeToString(sum[:])
	other := sha256.Sum256([]byte("something else"))
	bad := hex.EncodeToString(other[:])

	tests := []struct {
		name     string
		checksum http.HandlerFunc
		wantErr  bool
	}{
		{"matching checksum installs", serveChecksum(good), false},
		{"mismatched checksum refused", serveChecksum(bad), true},
		{"missing checksum refused", http.NotFound, true},
		{"malformed checksum refused", serveChecksum("not-a-digest"), true},
		{"empty checksum refused", serveChecksum(""), true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := composerTestServer(t, phar, tc.checksum)
			old := composerURL
			composerURL = srv.URL + "/composer.phar"
			t.Cleanup(func() { composerURL = old })

			root := t.TempDir()
			err := ensureComposer(context.Background(), root)
			if tc.wantErr && err == nil {
				t.Fatalf("ensureComposer succeeded, want error")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("ensureComposer: %v", err)
			}
			path := php.ComposerPhar(root)
			if tc.wantErr {
				if _, statErr := os.Stat(path); !os.IsNotExist(statErr) {
					t.Fatalf("phar present after refused download (stat err %v)", statErr)
				}
				return
			}
			got, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != string(phar) {
				t.Fatalf("installed phar = %q, want %q", got, phar)
			}
		})
	}
}
