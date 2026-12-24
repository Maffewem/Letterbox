package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func tryFrom(h http.Handler, ip, user, pw string, c *http.Cookie) int {
	r := httptest.NewRequest("POST", "/api/login", strings.NewReader(fmt.Sprintf(`{"username":%q,"password":%q}`, user, pw)))
	r.RemoteAddr = ip + ":1"
	if c != nil {
		r.AddCookie(c)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w.Code
}

func deviceOf(t *testing.T, h http.Handler) *http.Cookie {
	t.Helper()
	for _, c := range send(h, "GET", "/api/session", nil).Result().Cookies() {
		if c.Name == deviceCookie {
			if !c.HttpOnly || c.SameSite != http.SameSiteStrictMode {
				t.Fatalf("cookie flags: %+v", c)
			}
			return c
		}
	}
	t.Fatal("no device cookie")
	return nil
}

func TestStrangersCannotLockYouOut(t *testing.T) {
	anon, alex, sam := household(t)
	mine, sams := deviceOf(t, alex), deviceOf(t, sam)
	if len(send(anon, "GET", "/api/session", nil).Result().Cookies()) != 0 {
		t.Fatal("only someone signed in gets one")
	}
	wrong := 0
	for i := range 60 { // each from a new address
		if tryFrom(anon, fmt.Sprintf("81.2.69.%d", i+1), "alex", "wrong-guess", nil) == 401 {
			wrong++
		}
	}
	eq(t, "guesses let through", wrong, lockoutAfter*2)
	eq(t, "a new device waits", tryFrom(anon, "81.2.70.1", "alex", "alex-long-password", nil), 429)
	eq(t, "someone else's device waits", tryFrom(anon, "81.2.70.2", "alex", "alex-long-password", sams), 429)
	eq(t, "a made-up device waits", tryFrom(anon, "81.2.70.3", "alex", "alex-long-password", &http.Cookie{Name: deviceCookie, Value: "made-up"}), 429)
	eq(t, "your own does not", tryFrom(anon, "81.2.70.4", "alex", "alex-long-password", mine), 200)
	eq(t, "and that gives strangers no fresh guesses", tryFrom(anon, "81.2.70.5", "alex", "wrong-guess", nil), 429)

	bad := 0
	for range 20 { // a known device still cannot guess freely
		if tryFrom(anon, "81.2.70.6", "alex", "wrong-guess", mine) == 401 {
			bad++
		}
	}
	eq(t, "guesses from a known device", bad, lockoutAfter)
	eq(t, "no password, no entry", send(as(anon, mine), "GET", "/api/documents", nil).Code, 401)

	send(alex, "PATCH", "/api/users/2", map[string]any{"password": "marmalade-zebra-ladder"})
	if knownDevice(withCookie(sams), "sam") != "" {
		t.Error("a reset must forget old devices")
	}
}

func withCookie(c *http.Cookie) *http.Request {
	r := httptest.NewRequest("GET", "/", nil)
	r.AddCookie(c)
	return r
}

// Someone who guesses the moment each wait ends gets very few tries.
func TestWaitsGrowToADay(t *testing.T) {
	l := newLimiter()
	var at time.Duration
	tries := 0
	for at < 24*time.Hour {
		l.fail("user|alex", lockoutAfter*2)
		tries++
		if w := l.wait("user|alex"); w > 0 {
			at += w
		}
	}
	if tries > 25 {
		t.Errorf("%d tries on the first day", tries)
	}
	if w := l.wait("user|alex"); w < 11*time.Hour {
		t.Errorf("only %s by then", w)
	}
}
