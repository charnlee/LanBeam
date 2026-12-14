package main

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestMarkDownloaded(t *testing.T) {
	p := filepath.Join(t.TempDir(), "x.bin")
	os.WriteFile(p, []byte("x"), 0o644)
	markDownloaded(p)
	buf := make([]byte, 256)
	if n, err := unix.Getxattr(p, "com.apple.quarantine", buf); err != nil || n == 0 {
		t.Fatalf("quarantine not set: %v", err)
	}
}
