package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestBurstOfGuesses(t *testing.T) {
	anon, _, _ := household(t)
	var mu sync.Mutex
	var wg sync.WaitGroup
	got := map[int]int{}
	for i := range 30 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c := send(anon, "POST", "/api/login", map[string]any{"username": "alex", "password": fmt.Sprintf("guess-number-%d", i)}).Code
			mu.Lock()
			got[c]++
			mu.Unlock()
		}()
	}
	wg.Wait()
	if got[401] > lockoutAfter || got[401]+got[429] != 30 {
		t.Fatalf("%v", got)
	}
}

// Knowing the password must not give endless tries at the two-step code.
func TestCodeGuessesAreLimited(t *testing.T) {
	anon, _, sam := household(t)
	secret := b32.EncodeToString([]byte("12345678901234567890"))
	if _, err := DB.Exec("update users set totp_secret=? where username='sam'", secret); err != nil {
		t.Fatal(err)
	}
	_ = sam
	tried := 0
	for range 12 {
		send(anon, "POST", "/api/login", map[string]any{"username": "sam", "password": "sam-long-password"}) // asks for the code
		if send(anon, "POST", "/api/login", map[string]any{"username": "sam", "password": "sam-long-password", "code": "000000"}).Code == 401 {
			tried++
		}
	}
	if tried > lockoutAfter {
		t.Fatalf("%d guesses allowed", tried)
	}
}

func TestHostileUploadsAndValues(t *testing.T) {
	h := setup(t)
	if r := upload(h, "magic.txt", cryptMagic+strings.Repeat("x", 90)); r["error"] == nil {
		t.Error("took a file it could never open again")
	}
	r := upload(h, strings.Repeat("n", 5000)+".txt", "A letter with a very long file name")
	if r["error"] != nil {
		t.Fatal(r)
	}
	if _, err := makeBackup(); err != nil {
		t.Error("backups stopped:", err)
	}
	p := "/api/documents/" + itoa(int(r["id"].(float64)))
	for _, bad := range []map[string]any{{"title": nil}, {"title": " "}, {"tax_year": "');alert(1)//"}, {"doc_type": "<b>"}, {"amount": "lots"}, {"notes": []int{1}}} {
		if c := send(h, "PATCH", p, bad).Code; c != 422 {
			t.Errorf("%v: %d", bad, c)
		}
	}
	if c := send(h, "PATCH", p, map[string]any{"tax_year": "2025/26", "amount": 12.5, "doc_type": "Mortgage", "correspondent": ""}).Code; c != 200 {
		t.Errorf("good values refused: %d", c)
	}
	for _, name := range []string{"..", ".", "%2e%2e%2fukdocs.sqlite3"} {
		if c := send(h, "GET", "/api/backups/"+name, nil).Code; c == 200 {
			t.Errorf("served %q", name)
		}
	}
}

func TestBackupTimeAndPreviews(t *testing.T) {
	h := setup(t)
	img := filepath.Join(t.TempDir(), "a.jpg")
	if err := writeTestJPEG(img, 600, 800); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(img)
	id := itoa(int(upload(h, "a.jpg", string(b))["id"].(float64)))
	if err := os.RemoveAll(filepath.Join(dataDir(), "thumbs")); err != nil { // as after a restore
		t.Fatal(err)
	}
	remakeThumbs()
	if c := send(h, "GET", "/api/documents/"+id+"/thumb", nil).Code; c != 200 {
		t.Errorf("preview not redrawn: %d", c)
	}
	info, err := makeBackup()
	if err != nil || backupTime(info.Name) == "" {
		t.Fatal(info, err)
	}
	at, _ := time.Parse("2006-01-02T15:04:05", backupTime(info.Name))
	if d := time.Since(at); d < 0 || d > time.Minute {
		t.Errorf("backup time is off by %v", d)
	}
}

func TestNewerVersion(t *testing.T) {
	if !versionRe.MatchString(appVersion) {
		t.Fatalf("VERSION file says %q", appVersion)
	}
	for _, c := range []struct {
		a, b string
		want bool
	}{{"1.0.1", "1.0.0", true}, {"1.10.0", "1.9.9", true}, {"1.0.0", "1.0.0", false}, {"0.9.9", "1.0.0", false}, {"", "1.0.0", false}, {"<b>", "1.0.0", false}} {
		if newerVersion(c.a, c.b) != c.want {
			t.Errorf("%q newer than %q: want %v", c.a, c.b, c.want)
		}
	}
}

func TestUpdateCheck(t *testing.T) {
	reply := "99.0.0\n"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(reply)) }))
	defer srv.Close()
	was := updateURL
	updateURL = srv.URL
	defer func() { updateURL = was; update.latest, update.err = "", "" }()
	checkForUpdate()
	if v := versionInfo(); v["available"] != true || v["latest"] != "99.0.0" {
		t.Fatalf("%v", v)
	}
	reply = "<html>not a version"
	checkForUpdate()
	if v := versionInfo(); v["error"] == "" {
		t.Fatalf("believed nonsense: %v", v)
	}
}
