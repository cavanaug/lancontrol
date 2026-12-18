package switching

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"time"
)

const fallbackCacheLifetime = 7 * 24 * time.Hour

func fallbackCachePath(authority string) string {
	cache, err := os.UserCacheDir()
	if err != nil || !filepath.IsAbs(cache) {
		return ""
	}
	key := sha256.Sum256([]byte(authority))
	return filepath.Join(cache, "switchctl", "http-fallback-v1", hex.EncodeToString(key[:]))
}

func cachedHTTPFallback(path string) bool {
	if path == "" {
		return false
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	age := time.Since(info.ModTime())
	return age >= 0 && age < fallbackCacheLifetime
}

func rememberHTTPFallback(path string) {
	if path == "" {
		return
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return
	}
	// The file is deliberately empty; its modification time is the hint.
	file, err := os.CreateTemp(dir, "fallback-")
	if err != nil {
		return
	}
	defer os.Remove(file.Name())
	if file.Close() == nil {
		_ = os.Rename(file.Name(), path)
	}
}

func forgetHTTPFallback(path string) {
	if path != "" {
		_ = os.Remove(path)
	}
}
