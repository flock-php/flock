package api

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
)

// Info tells native apps where the daemon's HTTP API is and how to authenticate.
type Info struct {
	URL   string `json:"url"`
	Token string `json:"token"`
}

// InfoFile is <root>/api.json.
func InfoFile(root string) string { return filepath.Join(root, "api.json") }

// ReadInfo reads the api.json a running daemon published. It errors while no daemon
// is running: the file is removed on shutdown.
func ReadInfo(root string) (Info, error) {
	data, err := os.ReadFile(InfoFile(root))
	if err != nil {
		return Info{}, err
	}
	var info Info
	if err := json.Unmarshal(data, &info); err != nil {
		return Info{}, err
	}
	return info, nil
}

// WriteInfo generates a fresh token, writes api.json readable only by the user, and returns the token.
func WriteInfo(root, url string) (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	token := hex.EncodeToString(raw)

	data, err := json.MarshalIndent(Info{URL: url, Token: token}, "", "  ")
	if err != nil {
		return "", err
	}
	tmp := InfoFile(root) + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return "", err
	}
	return token, os.Rename(tmp, InfoFile(root))
}
