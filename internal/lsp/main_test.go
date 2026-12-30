package lsp

import (
	"os"
	"testing"
)

// TestMain keeps module cache files produced by tests out of the user's real
// cache directory.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "goimplens-test-cache-*")
	if err == nil {
		os.Setenv("GOIMPLENS_CACHE_DIR", dir)
	}
	code := m.Run()
	if err == nil {
		os.RemoveAll(dir)
	}
	os.Exit(code)
}
