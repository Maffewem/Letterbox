package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// as returns a handler that sends every request with this session cookie.
func as(h http.Handler, c *http.Cookie) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if c != nil {
			r.AddCookie(c)
		}
		h.ServeHTTP(w, r)
	})
}

func send(h http.Handler, method, path string, body any) *httptest.ResponseRecorder {
	b, _ := json.Marshal(body)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(method, path, bytes.NewReader(b)))
	return rec
}

func signIn(t *testing.T, h http.Handler, path string, body map[string]any) http.Handler {
	t.Helper()
	rec := send(h, "POST", path, body)
	if rec.Code != 200 || len(rec.Result().Cookies()) != 1 {
		t.Fatalf("%s: %d %s", path, rec.Code, rec.Body)
	}
	c := rec.Result().Cookies()[0]
	if !c.HttpOnly || c.SameSite != http.SameSiteStrictMode {
		t.Fatalf("cookie flags: %+v", c)
	}
	return as(h, c)
}

func household(t *testing.T) (anon, alex, sam http.Handler) {
	t.Helper()
	anon = setup(t)
	alex = signIn(t, anon, "/api/setup", map[string]any{"username": "alex", "name": "Alex", "password": "alex-long-password"})
	if rec := send(alex, "POST", "/api/users", map[string]any{"username": "sam", "name": "Sam", "password": "sam-long-password"}); rec.Code != 200 {
		t.Fatal(rec.Body)
	}
	sam = signIn(t, anon, "/api/login", map[string]any{"username": "sam", "password": "sam-long-password"})
	return
}

// Nothing about Alex's private document may reach Sam by any route.
func TestPrivateDocumentsStayPrivate(t *testing.T) {
	anon, alex, sam := household(t)
	secret := "Zanzibar Clinic Ltd\nInvoice\nDate: 3 March 2026\nPayment due 1 February 2027\nTotal due £431.77\nReference ZZQ99881\n"
	first := upload(alex, "zanzibar.txt", secret)
	id := itoa(int(first["id"].(float64)))
	col := send(alex, "POST", "/api/collections", map[string]any{"name": "Zanzibar matters"})
	var made map[string]any
	_ = json.Unmarshal(col.Body.Bytes(), &made)
	cid := itoa(int(made["id"].(float64)))
	send(alex, "POST", "/api/collections/"+cid+"/documents", map[string]any{"ids": []any{first["id"]}})
	send(alex, "PATCH", "/api/documents/"+id, map[string]any{"tags": []string{"zanzibartag"}, "person": "Zanzibarperson"})

	for _, p := range []string{"/api/documents/" + id, "/api/documents/" + id + "/file", "/api/documents/" + id + "/thumb",
		"/api/documents/" + id + "/suggest-rule", "/api/collections/" + cid, "/api/collections/" + cid + "/export.zip"} {
		if rec := send(sam, "GET", p, nil); rec.Code != 404 {
			t.Errorf("GET %s as sam: %d", p, rec.Code)
		}
		if rec := send(anon, "GET", p, nil); rec.Code != 401 {
			t.Errorf("GET %s signed out: %d", p, rec.Code)
		}
	}
	for _, c := range [][2]string{{"PATCH", ""}, {"DELETE", ""}, {"POST", "/reanalyse"}} {
		if rec := send(sam, c[0], "/api/documents/"+id+c[1], map[string]any{"title": "x"}); rec.Code != 404 {
			t.Errorf("%s as sam: %d", c[0], rec.Code)
		}
	}
	send(sam, "POST", "/api/documents/bulk", map[string]any{"ids": []any{first["id"]}, "add_tags": []string{"sam-was-here"}, "shared": true})
	for _, p := range []string{"/api/documents", "/api/documents?q=zanzibar", "/api/documents?archived=1", "/api/documents?collection=" + cid,
		"/api/meta", "/api/reminders?days=3000", "/api/shred", "/api/events", "/api/export.csv", "/api/collections",
		"/api/suggest?q=zan", "/api/rules/apply?dry_run=true", "/api/jobs"} {
		method := "GET"
		if strings.Contains(p, "rules/apply") {
			method = "POST"
		}
		body := send(sam, method, p, nil).Body.String()
		for _, leak := range []string{"anzibar", "431.77", "ZZQ99881"} {
			if strings.Contains(body, leak) {
				t.Errorf("%s shows sam %q: %s", p, leak, body)
			}
		}
	}
	for _, p := range []string{"/api/backups", "/api/backup", "/api/mirror/sync"} {
		method := "POST"
		if p == "/api/backups" {
			method = "GET"
		}
		if rec := send(sam, method, p, nil); rec.Code != 403 {
			t.Errorf("%s as a member: %d", p, rec.Code)
		}
	}

	// Sam uploading the same file gets their own private copy, with no hint that Alex has one.
	own := upload(sam, "zanzibar.txt", secret)
	if own["duplicate"] != false || own["id"] == first["id"] {
		t.Fatalf("sam's copy: %v", own)
	}
	ownID := itoa(int(own["id"].(float64)))
	if body := send(sam, "GET", "/api/documents/"+ownID, nil).Body.String(); strings.Contains(body, "Zanzibar matters") || !strings.Contains(body, `"similar":[]`) {
		t.Errorf("sam's copy refers to alex's: %s", body)
	}
	if rec := send(sam, "DELETE", "/api/documents/"+ownID, nil); rec.Code != 200 {
		t.Fatal(rec.Body)
	}
	if rec := send(alex, "GET", "/api/documents/"+id+"/file", nil); rec.Code != 200 {
		t.Fatalf("alex's file went with sam's: %d", rec.Code)
	}

	// Once shared, Sam can read and edit it, but not unshare or delete it.
	if rec := send(alex, "PATCH", "/api/documents/"+id, map[string]any{"shared": true}); rec.Code != 200 {
		t.Fatal(rec.Body)
	}
	if rec := send(sam, "PATCH", "/api/documents/"+id, map[string]any{"notes": "seen"}); rec.Code != 200 {
		t.Fatalf("sam edits shared: %d", rec.Code)
	}
	if rec := send(sam, "PATCH", "/api/documents/"+id, map[string]any{"shared": false}); rec.Code != 403 {
		t.Errorf("sam unshared it: %d", rec.Code)
	}
	if rec := send(sam, "DELETE", "/api/documents/"+id, nil); rec.Code != 403 {
		t.Errorf("sam deleted it: %d", rec.Code)
	}
}

func TestExistingLibraryGoesToFirstAccount(t *testing.T) {
	h := setup(t)
	r := upload(h, "p60.txt", samples["p60"])
	alex := signIn(t, h, "/api/setup", map[string]any{"username": "alex", "password": "alex-long-password"})
	if rec := send(alex, "GET", "/api/documents/"+itoa(int(r["id"].(float64))), nil); rec.Code != 200 {
		t.Fatalf("lost the existing document: %d", rec.Code)
	}
	if rec := send(h, "POST", "/api/setup", map[string]any{"username": "mallory", "password": "mallory-password"}); rec.Code != 401 {
		t.Fatalf("second setup: %d", rec.Code)
	}
}

func TestServerPasswordHasNoPopUp(t *testing.T) {
	h := setup(t)
	t.Setenv("UKDOCS_PASSWORD", "open-sesame")
	if rec := send(h, "GET", "/", nil); rec.Code != 200 {
		t.Fatalf("sign-in page: %d", rec.Code)
	}
	rec := send(h, "GET", "/api/documents", nil)
	if rec.Code != 401 || rec.Header().Get("WWW-Authenticate") != "" {
		t.Fatalf("locked: %d %v", rec.Code, rec.Header())
	}
	in := signIn(t, h, "/api/login", map[string]any{"password": "open-sesame"})
	if rec := send(in, "GET", "/api/documents", nil); rec.Code != 200 {
		t.Fatalf("signed in: %d", rec.Code)
	}
	req := httptest.NewRequest("GET", "/api/documents", nil)
	req.SetBasicAuth("", "open-sesame")
	scripted := httptest.NewRecorder()
	h.ServeHTTP(scripted, req)
	if scripted.Code != 200 {
		t.Fatalf("scripts: %d", scripted.Code)
	}
	t.Setenv("UKDOCS_PASSWORD", "changed")
	if rec := send(in, "GET", "/api/documents", nil); rec.Code != 401 {
		t.Fatalf("old session after password change: %d", rec.Code)
	}
}

func TestSignInHardening(t *testing.T) {
	anon, alex, sam := household(t)
	req := httptest.NewRequest("GET", "/api/documents", nil) // the server password alone no longer opens anything
	req.SetBasicAuth("", "anything")
	rec := httptest.NewRecorder()
	anon.ServeHTTP(rec, req)
	if rec.Code != 401 {
		t.Fatalf("basic auth: %d", rec.Code)
	}
	req = httptest.NewRequest("POST", "/api/collections", strings.NewReader(`{"name":"x"}`))
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	rec = httptest.NewRecorder()
	alex.ServeHTTP(rec, req)
	if rec.Code != 403 {
		t.Fatalf("cross-site write: %d", rec.Code)
	}

	// two-step: a code is needed, and works once
	var start map[string]string
	_ = json.Unmarshal(send(sam, "POST", "/api/account/two-step", map[string]any{"action": "start", "password": "sam-long-password"}).Body.Bytes(), &start)
	step := uint64(time.Now().Unix() / 30)
	if rec := send(sam, "POST", "/api/account/two-step", map[string]any{"action": "confirm", "code": totpCode(start["secret"], step-1)}); rec.Code != 200 {
		t.Fatal(rec.Body)
	}
	creds := map[string]any{"username": "sam", "password": "sam-long-password"}
	if rec := send(anon, "POST", "/api/login", creds); !strings.Contains(rec.Body.String(), "need_code") || len(rec.Result().Cookies()) != 0 {
		t.Fatalf("no code: %s", rec.Body)
	}
	creds["code"] = totpCode(start["secret"], step-1)
	if rec := send(anon, "POST", "/api/login", creds); rec.Code != 401 {
		t.Fatalf("reused code: %d", rec.Code)
	}
	creds["code"] = totpCode(start["secret"], step)
	signIn(t, anon, "/api/login", creds)

	// an administrator's reset signs the person out everywhere
	var users []User
	_ = json.Unmarshal(send(alex, "GET", "/api/users", nil).Body.Bytes(), &users)
	send(alex, "PATCH", "/api/users/"+itoa(int(users[1].ID)), map[string]any{"password": "brand-new-password"})
	if rec := send(sam, "GET", "/api/documents", nil); rec.Code != 401 {
		t.Fatalf("still signed in after reset: %d", rec.Code)
	}

	for i := 0; i < lockoutAfter; i++ {
		send(anon, "POST", "/api/login", map[string]any{"username": "alex", "password": "wrong"})
	}
	if rec := send(anon, "POST", "/api/login", map[string]any{"username": "alex", "password": "alex-long-password"}); rec.Code != 429 {
		t.Fatalf("no lockout: %d", rec.Code)
	}
}

// RFC 6238 test vector, to be sure real authenticator apps will agree.
func TestTOTPVector(t *testing.T) {
	if got := totpCode(b32.EncodeToString([]byte("12345678901234567890")), 59/30); got != "287082" {
		t.Fatal(got)
	}
}
