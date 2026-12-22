package main

// Encryption of stored files and backups, on when UKDOCS_KEY (or UKDOCS_KEY_FILE) is set.
//
// Everything here is symmetric with 256-bit keys: AES-256-GCM, with keys from PBKDF2 and HKDF
// (SHA-256). Quantum computers break public-key methods such as RSA and elliptic curves; against
// these the best known attack only halves the key strength, which still leaves 128 bits.
//
// File layout: magic (8) | passphrase salt (16) | file salt (16) | chunks of up to 64 KiB, each
// followed by its 16-byte tag. Each chunk's nonce holds its number and whether it is the last, so
// chunks cannot be reordered, dropped or cut off unnoticed. A file needs only the passphrase to open.

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	cryptMagic   = "\x00LBXENC1"
	cryptHeader  = 8 + 16 + 16
	cryptChunk   = 64 << 10
	minKeyLength = 16
	encSuffix    = ".enc"
)

var errWrongKey = errors.New("wrong key, or the file is damaged")

var crypt struct {
	sync.Mutex
	pass    string            // "" when encryption is off
	salt    []byte            // this library's passphrase salt
	masters map[string][]byte // passphrase salt -> master key (slow to work out, so kept)
}

func encOn() bool {
	crypt.Lock()
	defer crypt.Unlock()
	return crypt.pass != ""
}

func passphrase() (string, error) {
	pass := os.Getenv("UKDOCS_KEY")
	if f := os.Getenv("UKDOCS_KEY_FILE"); pass == "" && f != "" {
		b, err := os.ReadFile(expandHome(f))
		if err != nil {
			return "", fmt.Errorf("UKDOCS_KEY_FILE: %w", err)
		}
		if pass = strings.TrimSpace(string(b)); pass == "" {
			return "", errors.New("UKDOCS_KEY_FILE is empty")
		}
	}
	if pass != "" && len(pass) < minKeyLength {
		return "", fmt.Errorf("UKDOCS_KEY must be at least %d characters", minKeyLength)
	}
	return pass, nil
}

func setPassphrase(pass string, salt []byte) {
	crypt.Lock()
	defer crypt.Unlock()
	crypt.pass, crypt.salt, crypt.masters = pass, salt, map[string][]byte{}
}

func masterKey(salt []byte) ([]byte, error) {
	crypt.Lock()
	defer crypt.Unlock()
	if crypt.pass == "" {
		return nil, errors.New("this file is encrypted: set UKDOCS_KEY to open it")
	}
	if k := crypt.masters[string(salt)]; k != nil {
		return k, nil
	}
	k, err := pbkdf2.Key(sha256.New, crypt.pass, salt, pbkdf2Rounds, 32)
	if err == nil {
		crypt.masters[string(salt)] = k
	}
	return k, err
}

// startEncryption reads the key and refuses to run with a missing or different one: carrying on
// would leave documents unreadable, or encrypted under two keys.
func startEncryption() error {
	setPassphrase("", nil)
	pass, err := passphrase()
	if err != nil {
		return err
	}
	saved, check := getSetting(DB, "enc_salt"), getSetting(DB, "enc_check")
	if pass == "" {
		if saved != "" {
			return errors.New("this library is encrypted: set UKDOCS_KEY to the key it was encrypted with")
		}
		return nil
	}
	salt, err := hex.DecodeString(saved)
	if err != nil {
		return fmt.Errorf("enc_salt: %w", err)
	}
	if saved == "" {
		salt = make([]byte, 16)
		_, _ = rand.Read(salt)
	}
	setPassphrase(pass, salt)
	master, err := masterKey(salt)
	if err != nil {
		return err
	}
	c, err := hkdf.Key(sha256.New, master, nil, "letterbox key check", 32)
	if err != nil {
		return err
	}
	if saved != "" {
		if subtle.ConstantTimeCompare([]byte(hex.EncodeToString(c)), []byte(check)) != 1 {
			return errors.New("UKDOCS_KEY is not the key this library was encrypted with")
		}
		return nil
	}
	if err := setSetting(DB, "enc_check", hex.EncodeToString(c)); err != nil {
		return err
	}
	return setSetting(DB, "enc_salt", hex.EncodeToString(salt))
}

func fileAEAD(header []byte) (cipher.AEAD, error) {
	master, err := masterKey(header[8:24])
	if err != nil {
		return nil, err
	}
	key, err := hkdf.Key(sha256.New, master, header[24:40], "letterbox file v1", 32)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func chunkNonce(n uint64, last bool) []byte {
	nonce := make([]byte, 12)
	binary.BigEndian.PutUint64(nonce[3:11], n)
	if last {
		nonce[11] = 1
	}
	return nonce
}

// ---------------------------------------------------------------- streams
type encWriter struct {
	w      io.Writer
	aead   cipher.AEAD
	header []byte
	buf    []byte
	n      uint64
}

// newEncWriter encrypts what is written to it. Close finishes the file but does not close w.
func newEncWriter(w io.Writer) (io.WriteCloser, error) {
	crypt.Lock()
	salt := crypt.salt
	crypt.Unlock()
	header := append([]byte(cryptMagic), salt...)
	header = append(header, make([]byte, 16)...)
	if len(header) != cryptHeader {
		return nil, errors.New("encryption is not set up")
	}
	_, _ = rand.Read(header[24:])
	aead, err := fileAEAD(header)
	if err != nil {
		return nil, err
	}
	if _, err := w.Write(header); err != nil {
		return nil, err
	}
	return &encWriter{w: w, aead: aead, header: header}, nil
}

func (e *encWriter) flush(chunk []byte, last bool) error {
	_, err := e.w.Write(e.aead.Seal(nil, chunkNonce(e.n, last), chunk, e.header))
	e.n++
	return err
}

func (e *encWriter) Write(p []byte) (int, error) {
	e.buf = append(e.buf, p...)
	i := 0
	for ; len(e.buf)-i > cryptChunk; i += cryptChunk { // always hold some back: the last chunk is marked
		if err := e.flush(e.buf[i:i+cryptChunk], false); err != nil {
			return 0, err
		}
	}
	e.buf = append(e.buf[:0], e.buf[i:]...)
	return len(p), nil
}

func (e *encWriter) Close() error { return e.flush(e.buf, true) }

type decReader struct {
	r      io.Reader
	aead   cipher.AEAD
	header []byte
	ahead  []byte // ciphertext read but not yet opened
	plain  []byte
	n      uint64
	done   bool
}

func newDecReader(r io.Reader) (io.Reader, error) {
	header := make([]byte, cryptHeader)
	if _, err := io.ReadFull(r, header); err != nil || string(header[:8]) != cryptMagic {
		return nil, errors.New("not a Letterbox encrypted file")
	}
	aead, err := fileAEAD(header)
	if err != nil {
		return nil, err
	}
	return &decReader{r: r, aead: aead, header: header}, nil
}

func (d *decReader) Read(p []byte) (int, error) {
	for len(d.plain) == 0 {
		if d.done {
			return 0, io.EOF
		}
		const full = cryptChunk + 16
		buf := make([]byte, full+1) // one byte more than a chunk shows whether another follows
		k := copy(buf, d.ahead)
		m, err := io.ReadFull(d.r, buf[k:])
		if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
			return 0, err
		}
		buf = buf[:k+m]
		last := len(buf) <= full
		chunk := buf
		if !last {
			chunk, d.ahead = buf[:full], []byte{buf[full]}
		}
		plain, err := d.aead.Open(nil, chunkNonce(d.n, last), chunk, d.header)
		if err != nil {
			return 0, errWrongKey
		}
		d.plain, d.done = plain, last
		d.n++
	}
	n := copy(p, d.plain)
	d.plain = d.plain[n:]
	return n, nil
}

// ---------------------------------------------------------------- stored files
type storedFile struct {
	io.Reader
	f      *os.File
	sealed bool
}

func (s *storedFile) Close() error { return s.f.Close() }

// openStored opens a stored file for reading, decrypting it if it is encrypted.
func openStored(path string) (*storedFile, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	magic := make([]byte, 8)
	n, _ := io.ReadFull(f, magic)
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		f.Close()
		return nil, err
	}
	if string(magic[:n]) != cryptMagic {
		return &storedFile{Reader: f, f: f}, nil
	}
	r, err := newDecReader(f)
	if err != nil {
		f.Close()
		return nil, err
	}
	return &storedFile{Reader: r, f: f, sealed: true}, nil
}

// seal encrypts a file where it stands. The new copy is read back and compared before it
// replaces the old one, because the old one may be the only copy there is.
func seal(path string) error {
	if !encOn() {
		return nil
	}
	in, err := openStored(path)
	if err != nil {
		return err
	}
	defer in.Close()
	if in.sealed {
		return nil
	}
	tmp := filepath.Join(filepath.Dir(path), "."+filepath.Base(path)+".sealing")
	defer os.Remove(tmp)
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer out.Close()
	enc, err := newEncWriter(out)
	if err != nil {
		return err
	}
	want := sha256.New()
	if _, err := io.Copy(io.MultiWriter(enc, want), in); err != nil {
		return err
	}
	if err := errors.Join(enc.Close(), out.Sync(), out.Close()); err != nil {
		return err
	}
	back, err := openStored(tmp)
	if err != nil {
		return err
	}
	defer back.Close()
	got := sha256.New()
	if _, err := io.Copy(got, back); err != nil {
		return err
	}
	if !bytes.Equal(got.Sum(nil), want.Sum(nil)) {
		return errors.New("the encrypted copy did not match, so the file was left as it was")
	}
	return os.Rename(tmp, path)
}

// plainPath gives a path that pdftotext and friends can read. Call cleanup when finished.
func plainPath(path string) (string, func(), error) {
	if !encOn() {
		return path, func() {}, nil
	}
	in, err := openStored(path)
	if err != nil {
		return "", nil, err
	}
	defer in.Close()
	dir, err := os.MkdirTemp(sub("tmp"), "open")
	if err != nil {
		return "", nil, err
	}
	cleanup := func() { os.RemoveAll(dir) }
	p := filepath.Join(dir, "file"+filepath.Ext(path))
	out, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY, 0o600)
	if err == nil {
		_, err = io.Copy(out, in)
		err = errors.Join(err, out.Close())
	}
	if err != nil {
		cleanup()
		return "", nil, err
	}
	return p, cleanup, nil
}

// serveStored sends a stored file to the browser. Content-Type must already be set.
func serveStored(w http.ResponseWriter, r *http.Request, path string) {
	f, err := openStored(path)
	if err != nil {
		httpErr(w, 500, "Could not open this file: "+err.Error())
		return
	}
	defer f.Close()
	mod := time.Time{}
	if st, err := f.f.Stat(); err == nil {
		mod = st.ModTime()
	}
	var body io.ReadSeeker = f.f
	if f.sealed {
		b, err := io.ReadAll(f)
		if err != nil {
			httpErr(w, 500, "Could not open this file: "+err.Error())
			return
		}
		body = bytes.NewReader(b)
	}
	http.ServeContent(w, r, "", mod, body)
}

// sealLibrary lists what is stored now and returns a function that encrypts whatever is not yet.
// Listing first means it never touches a file that is still being read in.
func sealLibrary() func() {
	if !encOn() {
		return func() {}
	}
	ents, _ := os.ReadDir(sub("tmp")) // left over from a crash: nothing uses these after a restart
	for _, e := range ents {
		os.RemoveAll(filepath.Join(sub("tmp"), e.Name()))
	}
	var files []string
	for _, d := range []string{"originals", "thumbs"} {
		_ = filepath.Walk(filepath.Join(dataDir(), d), func(p string, info os.FileInfo, err error) error {
			if err != nil || info.IsDir() {
				return nil
			}
			if strings.HasSuffix(p, ".sealing") {
				os.Remove(p)
				return nil
			}
			files = append(files, p)
			return nil
		})
	}
	backups := backupFiles()
	return func() {
		bad := 0
		note := func(p string, err error) {
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				bad++
				log.Printf("WARNING: could not encrypt %s: %v", filepath.Base(p), err)
			}
		}
		for _, p := range files {
			note(p, seal(p))
		}
		for _, p := range backups {
			if !strings.HasSuffix(p, encSuffix) {
				err := seal(p)
				if err == nil {
					err = os.Rename(p, p+encSuffix)
				}
				note(p, err)
			}
		}
		if bad == 0 {
			log.Printf("Encryption is on: %d stored files and %d backups are encrypted", len(files), len(backups))
		}
	}
}

// decryptFile is "letterbox decrypt <in> <out>", for opening a backup on any computer.
func decryptFile(in, out string) error {
	pass, err := passphrase()
	if err != nil {
		return err
	}
	if pass == "" {
		return errors.New("set UKDOCS_KEY to the key it was encrypted with")
	}
	setPassphrase(pass, nil)
	src, err := openStored(in)
	if err != nil {
		return err
	}
	defer src.Close()
	if !src.sealed {
		return errors.New("this file is not encrypted")
	}
	dst, err := os.OpenFile(out, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(dst, src)
	if err = errors.Join(err, dst.Close()); err != nil {
		os.Remove(out) // never leave half a file that looks whole
	}
	return err
}
