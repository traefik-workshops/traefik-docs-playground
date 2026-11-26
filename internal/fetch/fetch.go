// Package fetch downloads files once and keeps them in a local cache directory.
package fetch

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
)

// Cached returns the body of url, from dir when an earlier call stored it there.
func Cached(dir, url string) ([]byte, error) {
	key := sha256.Sum256([]byte(url))
	cached := filepath.Join(dir, hex.EncodeToString(key[:]))
	if data, err := os.ReadFile(cached); err == nil {
		return data, nil
	}

	resp, err := http.Get(url)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s: %s", url, resp.Status)
	}
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("GET %s: %w", url, err)
	}

	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	return data, os.WriteFile(cached, data, 0o644)
}
