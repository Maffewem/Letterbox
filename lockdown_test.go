package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

func with(h http.Handler, method, path, remote string, head map[string]string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader("{}"))
	if remote != "" {
		r.RemoteAddr = remote
	}
	for k, v := range head {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

// Every address in the source must refuse someone who has not signed in, whatever they send with it.
func TestEveryAddressNeedsSignIn(t *testing.T) {
	anon, alex, _ := household(t)
	id := itoa(int(upload(alex, "secret.txt", "Zanzibar Clinic Ltd\nInvoice\nTotal due £431.77\n")["id"].(float64)))
	files, _ := filepath.Glob("*.go")
	re := regexp.MustCompile(`HandleFunc\("([A-Z]+) (/[^"]*)"`)
	open := map[string]bool{"GET /healthz": true, "GET /{$}": true, "GET /api/session": true, "POST /api/login": true, "POST /api/logout": true}
	n := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, _ := os.ReadFile(f)
		for _, m := range re.FindAllStringSubmatch(string(src), -1) {
			if open[m[1]+" "+m[2]] {
				continue
			}
			n++
			path := strings.NewReplacer("{id}", id, "{name}", "letterbox-backup-20260101-000000.zip").Replace(m[2])
			for _, head := range []map[string]string{nil, {"Cookie": "lb_session=guess"}, {"Cookie": "lb_session="}, {"Authorization": "Basic YWxleDphbGV4LWxvbmctcGFzc3dvcmQ="},
				{"X-Forwarded-For": "127.0.0.1"}, {"X-Original-Url": "/", "X-Rewrite-Url": "/"}, {"X-Http-Method-Override": "GET"}} {
				if w := with(anon, m[1], path, "", head); w.Code != 401 || strings.Contains(w.Body.String(), "Zanzibar") {
					t.Errorf("%s %s with %v: %d %s", m[1], path, head, w.Code, w.Body)
				}
			}
		}
	}
	if n < 45 {
		t.Fatal("only found", n, "addresses")
	}
	for _, p := range []string{"/", "/api/session", "/healthz"} {
		if b := send(anon, "GET", p, nil).Body.String(); strings.Contains(b, "Zanzibar") || strings.Contains(b, "Alex") || strings.Contains(b, "encrypted_files\":") {
			t.Error(p, "tells a stranger too much")
		}
	}
}

func TestVisitorAddress(t *testing.T) {
	for _, c := range []struct{ name, remote, xff, cf, want string }{
		{"direct", "81.2.69.142:5000", "", "", "81.2.69.142"},
		{"direct, forged headers", "81.2.69.142:5000", "1.1.1.1", "2.2.2.2", "81.2.69.142"},
		{"tunnel then Caddy", "172.18.0.3:5000", "172.18.0.9", "81.2.69.142", "81.2.69.142"},
		{"Caddy facing the internet", "172.18.0.3:5000", "81.2.69.142", "", "81.2.69.142"},
		{"Caddy facing the internet, forged", "172.18.0.3:5000", "9.9.9.9, 81.2.69.142", "2.2.2.2", "81.2.69.142"},
		{"at home", "192.168.1.20:5000", "", "", "192.168.1.20"},
		{"nonsense", "172.18.0.3:5000", "<script>", "'; drop", "172.18.0.3"},
	} {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = c.remote
		if c.xff != "" {
			r.Header.Set("X-Forwarded-For", c.xff)
		}
		if c.cf != "" {
			r.Header.Set("Cf-Connecting-Ip", c.cf)
		}
		eq(t, c.name, clientIP(r), c.want)
	}
	a, b := httptest.NewRequest("GET", "/", nil), httptest.NewRequest("GET", "/", nil)
	a.RemoteAddr, b.RemoteAddr = "[2a00:23c5:1:2::1]:5", "[2a00:23c5:1:2:ffff::9]:5"
	eq(t, "one home, one limit", limitKey(a), limitKey(b))
}

func TestPlainHTTPIsTurnedAway(t *testing.T) {
	anon, _, _ := household(t)
	plain := map[string]string{"Cf-Visitor": `{"scheme":"http"}`, "Host": "x"}
	w := with(anon, "GET", "/?a=1", "", plain)
	if w.Code != 308 || w.Header().Get("Location") != "https://example.com/?a=1" {
		t.Fatal(w.Code, w.Header())
	}
	if w := with(anon, "POST", "/api/login", "", plain); w.Code != 403 {
		t.Fatal(w.Code)
	}
	if w := with(anon, "GET", "/", "", map[string]string{"Cf-Visitor": `{"scheme":"https"}`}); w.Code != 200 {
		t.Fatal(w.Code)
	}
	if w := with(anon, "GET", "/healthz", "", plain); w.Code != 200 {
		t.Fatal(w.Code)
	}
}

// A new, empty library (say, after its storage was lost) must not be there for a stranger to claim.
func TestUnclaimedLibraryIsClosedToTheInternet(t *testing.T) {
	h := setup(t)
	outside := map[string]string{"Cf-Ray": "abc-MAN", "Cf-Connecting-Ip": "81.2.69.142"}
	for _, p := range []string{"GET /api/documents", "GET /api/meta", "GET /api/export.csv", "POST /api/setup", "POST /api/login", "POST /api/backup"} {
		m, path, _ := strings.Cut(p, " ")
		if w := with(h, m, path, "", outside); w.Code != 403 {
			t.Error(p, w.Code)
		}
		if w := with(h, m, path, "81.2.69.142:99", nil); w.Code != 403 {
			t.Error("direct", p, w.Code)
		}
	}
	if w := with(h, "GET", "/api/documents", "192.168.1.20:99", nil); w.Code != 200 {
		t.Error("at home", w.Code)
	}
	t.Setenv("UKDOCS_PASSWORD", "a-server-password")
	if w := with(h, "GET", "/api/documents", "", outside); w.Code != 401 {
		t.Error("with a password", w.Code)
	}
}

func TestServerPasswordGuessesAreLimitedOverall(t *testing.T) {
	h := setup(t)
	t.Setenv("UKDOCS_PASSWORD", "a-server-password")
	blocked := false
	for i := range 40 {
		r := httptest.NewRequest("POST", "/api/login", strings.NewReader(`{"password":"guess"}`))
		r.RemoteAddr = fmt.Sprintf("81.2.69.%d:1", i+1)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		blocked = blocked || w.Code == 429
	}
	if !blocked {
		t.Fatal("changing address gives endless guesses")
	}
}

func TestFloodDoesNotResetLockouts(t *testing.T) {
	l := newLimiter()
	for range lockoutAfter {
		l.fail("user|alex", lockoutAfter)
	}
	l.fail("user|sam", 20)
	l.fail("user|sam", 20)
	for i := range limiterSize * 3 {
		l.fail(fmt.Sprint("user|made-up-", i), 20)
	}
	if l.wait("user|alex") < time.Second {
		t.Error("the lockout was forgotten")
	}
	if l.m["user|sam"] == nil {
		t.Error("earlier guesses were forgotten")
	}
	if len(l.m) > limiterSize+1 {
		t.Error("no limit on memory:", len(l.m))
	}
}

func TestNothingPrivateIsCached(t *testing.T) {
	_, alex, _ := household(t)
	id := itoa(int(upload(alex, "a.txt", "hello")["id"].(float64)))
	for _, p := range []string{"/api/documents", "/api/documents/" + id, "/api/documents/" + id + "/file", "/api/export.csv", "/api/meta"} {
		if c := send(alex, "GET", p, nil).Header().Get("Cache-Control"); c != "no-store" {
			t.Errorf("%s: %q", p, c)
		}
	}
}

func TestFailedSignInsAreTrimmed(t *testing.T) {
	setup(t)
	if _, err := DB.Exec("insert into signins(ts,username,ip,what) values('2026-01-01','alex','','signed in')"); err != nil {
		t.Fatal(err)
	}
	if _, err := DB.Exec("with recursive c(n) as (select 1 union all select n+1 from c where n<3000) insert into signins(ts,username,ip,what) select '2026-01-02','x','','failed' from c"); err != nil {
		t.Fatal(err)
	}
	logSignin(httptest.NewRequest("GET", "/", nil), "x", "failed")
	var failed, good int
	_ = DB.QueryRow("select sum(what='failed'),sum(what='signed in') from signins").Scan(&failed, &good)
	if failed != keepFailed || good != 1 {
		t.Fatal(failed, good)
	}
}
