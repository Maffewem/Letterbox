package main

import (
	"archive/zip"
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const testKey = "test-only-key-0123456789"

func setupEncrypted(t *testing.T) http.Handler {
	h := setup(t)
	t.Setenv("UKDOCS_KEY", testKey)
	if err := startEncryption(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { setPassphrase("", nil) })
	return h
}

func encBytes(t *testing.T, b []byte) []byte {
	t.Helper()
	var out bytes.Buffer
	w, err := newEncWriter(&out)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < len(b); i += 7000 { // uneven writes, like a real copy
		_, _ = w.Write(b[i:min(i+7000, len(b))])
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func decBytes(b []byte) ([]byte, error) {
	r, err := newDecReader(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	return io.ReadAll(r)
}

func TestFileFormat(t *testing.T) {
	setupEncrypted(t)
	for _, n := range []int{0, 1, cryptChunk - 1, cryptChunk, cryptChunk + 1, 2 * cryptChunk, 3*cryptChunk + 77} {
		plain := make([]byte, n)
		_, _ = rand.Read(plain)
		enc := encBytes(t, plain)
		got, err := decBytes(enc)
		if err != nil || !bytes.Equal(got, plain) {
			t.Fatalf("%d bytes: %v", n, err)
		}
		p := filepath.Join(t.TempDir(), "x")
		_ = os.WriteFile(p, enc, 0o600)
		if s := plainSize(p, int64(len(enc))); s != int64(n) {
			t.Fatalf("plainSize %d, want %d", s, n)
		}
	}
	plain := make([]byte, 3*cryptChunk)
	enc := encBytes(t, plain)
	const c = cryptChunk + 16
	swapped := append([]byte{}, enc...)
	copy(swapped[cryptHeader:], enc[cryptHeader+c:cryptHeader+2*c])
	copy(swapped[cryptHeader+c:], enc[cryptHeader:cryptHeader+c])
	flipped := append([]byte{}, enc...)
	flipped[len(flipped)/2] ^= 1
	for name, bad := range map[string][]byte{"cut at a chunk": enc[:cryptHeader+2*c], "cut mid chunk": enc[:len(enc)-5],
		"swapped": swapped, "flipped": flipped, "extended": append(append([]byte{}, enc...), 0)} {
		if _, err := decBytes(bad); err == nil {
			t.Errorf("%s: opened without complaint", name)
		}
	}
	setPassphrase("a different key entirely", nil)
	if _, err := decBytes(enc); err == nil {
		t.Error("opened with the wrong key")
	}
}

func TestEncryptedLibrary(t *testing.T) {
	h := setup(t)
	before := upload(h, "before.txt", samples["p60"]) // stored before encryption was switched on
	oldBackup, err := makeBackup()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("UKDOCS_KEY", testKey)
	if err := startEncryption(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { setPassphrase("", nil) })
	sealLibrary()()
	mirror := t.TempDir()
	t.Setenv("UKDOCS_MIRROR_DIR", mirror)
	text := "Northumbria Living Water\nBill date 3 March 2026\nNew charges this bill £227.32\n"
	after := upload(h, "after.txt", text)

	_ = filepath.Walk(dataDir(), func(p string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() || strings.Contains(info.Name(), "sqlite3") {
			return nil
		}
		b, _ := os.ReadFile(p)
		if !strings.HasPrefix(string(b), cryptMagic) {
			t.Errorf("%s is readable on disk", p)
		}
		return nil
	})
	for id, want := range map[any]string{before["id"]: samples["p60"], after["id"]: text} {
		p := "/api/documents/" + itoa(int(id.(float64))) + "/file"
		if rec := send(h, "GET", p, nil); rec.Body.String() != want {
			t.Errorf("%s: %d %q", p, rec.Code, rec.Body)
		}
		req := httptest.NewRequest("GET", p, nil) // PDF viewers ask for ranges
		req.Header.Set("Range", "bytes=5-9")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != 206 || rec.Body.String() != want[5:10] {
			t.Errorf("range: %d %q", rec.Code, rec.Body)
		}
	}
	if upload(h, "again.txt", text)["duplicate"] != true {
		t.Error("duplicate not noticed")
	}
	found := false
	_ = filepath.Walk(mirror, func(p string, info os.FileInfo, err error) error {
		if b, _ := os.ReadFile(p); string(b) == text {
			found = true
		}
		return nil
	})
	if !found {
		t.Error("the cloud folder copy should be readable")
	}

	if _, err := os.Stat(filepath.Join(sub("backups"), oldBackup.Name+encSuffix)); err != nil {
		t.Error("older backup was not encrypted:", err)
	}
	b, err := makeBackup()
	if err != nil || !strings.HasSuffix(b.Name, ".zip.enc") {
		t.Fatal(b, err)
	}
	out := filepath.Join(t.TempDir(), "restored.zip")
	if err := decryptFile(filepath.Join(sub("backups"), b.Name), out); err != nil {
		t.Fatal(err)
	}
	zr, err := zip.OpenReader(out)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	texts := 0
	for _, f := range zr.File {
		r, _ := f.Open()
		c, _ := io.ReadAll(r)
		if string(c) == text || string(c) == samples["p60"] {
			texts++
		}
	}
	if texts != 2 {
		t.Errorf("restored %d of 2 documents", texts)
	}
}

func TestKeyIsRemembered(t *testing.T) {
	setupEncrypted(t)
	if err := startEncryption(); err != nil {
		t.Fatal("same key:", err)
	}
	t.Setenv("UKDOCS_KEY", "some-other-key-987654")
	if startEncryption() == nil {
		t.Error("started with the wrong key")
	}
	t.Setenv("UKDOCS_KEY", "")
	if startEncryption() == nil {
		t.Error("started with no key")
	}
	t.Setenv("UKDOCS_KEY", "short")
	if startEncryption() == nil {
		t.Error("accepted a short key")
	}
}

func TestPostQuantumHTTPS(t *testing.T) {
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), NotAfter: time.Now().Add(time.Hour), DNSNames: []string{"x"}}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	get := func(groups []tls.CurveID) (string, error) {
		srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, connectionKind(r)) }))
		srv.Config.ErrorLog = nil
		srv.TLS = tlsConfig()
		srv.TLS.Certificates = []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}
		srv.StartTLS()
		defer srv.Close()
		c := http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true, CurvePreferences: groups}}}
		res, err := c.Get(srv.URL)
		if err != nil {
			return "", err
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return string(b), nil
	}
	if k, err := get(nil); k != "post-quantum" { // what an up-to-date client offers by default
		t.Fatalf("modern client: %q %v", k, err)
	}
	if k, err := get([]tls.CurveID{tls.X25519}); k != "https" {
		t.Fatalf("older client: %q %v", k, err)
	}
	t.Setenv("UKDOCS_TLS_PQ_ONLY", "1")
	if _, err := get([]tls.CurveID{tls.X25519}); err == nil {
		t.Fatal("older client let in despite UKDOCS_TLS_PQ_ONLY")
	}
}
