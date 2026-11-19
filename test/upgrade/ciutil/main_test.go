package main

import (
	"crypto/ed25519"
	"encoding/base64"
	"os"
	"path/filepath"
	"testing"

	"github.com/xiaoguan521/cacheos/internal/pkgsig"
)

// 签出的包签名必须能被 pkgsig 以对应公钥验过；改动一个字节的包必须验不过。
func TestSignedPackageVerifiesWithGeneratedPublicKey(t *testing.T) {
	dir := t.TempDir()
	if err := run([]string{"keygen", dir}); err != nil {
		t.Fatal(err)
	}
	pkg := filepath.Join(dir, "pkg.tar.gz")
	data := []byte("engine package bytes")
	if err := os.WriteFile(pkg, data, 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "pkg.sig")
	if err := run([]string{"sign-package", filepath.Join(dir, "priv.b64"), "sycache", "0.2.4", "amd64", "standard", pkg, out}); err != nil {
		t.Fatal(err)
	}
	pubRaw, err := os.ReadFile(filepath.Join(dir, "pub.b64"))
	if err != nil {
		t.Fatal(err)
	}
	pub, err := base64.StdEncoding.DecodeString(string(pubRaw))
	if err != nil {
		t.Fatal(err)
	}
	keys := map[string]ed25519.PublicKey{pkgsig.CIKeyID: pub}
	sigJSON, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pkgsig.Check(data, sigJSON, "sycache", "amd64", keys); err != nil {
		t.Fatalf("freshly signed package rejected: %v", err)
	}
	if _, err := pkgsig.Check(append([]byte("x"), data...), sigJSON, "sycache", "amd64", keys); err == nil {
		t.Fatal("a modified package was accepted")
	}
}
