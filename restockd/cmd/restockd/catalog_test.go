package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aead.dev/minisign"
)

func TestCatalogKeygenPublicKeyFormat(t *testing.T) {
	t.Setenv("MINISIGN_PASSWORD", "test")
	out := filepath.Join(t.TempDir(), "catalog")
	if got := catalogCmd([]string{"keygen", "--out", out}); got != 0 {
		t.Fatalf("keygen returned %d", got)
	}

	data, err := os.ReadFile(out + ".pub")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(string(data), "\n") {
		t.Fatal("public key file must end with a newline")
	}
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("public key file has %d lines, want 2", len(lines))
	}
	var pub minisign.PublicKey
	if err := pub.UnmarshalText(data); err != nil {
		t.Fatal(err)
	}
	if lines[1] != pub.String() {
		t.Fatal("last line is not the public key")
	}
}
