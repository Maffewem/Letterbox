package main

import (
	"net/http/httptest"
	"testing"
)

func TestHTTPSBehindProxies(t *testing.T) {
	setup(t)
	for _, c := range []struct {
		name string
		head map[string]string
		want string
	}{
		{"plain", nil, "http"},
		{"one proxy", map[string]string{"X-Forwarded-Proto": "https"}, "proxy"},
		{"Cloudflare then Caddy", map[string]string{"X-Forwarded-Proto": "http", "Cf-Visitor": `{"scheme":"https"}`}, "proxy"},
		{"Cloudflare over plain http", map[string]string{"X-Forwarded-Proto": "http", "Cf-Visitor": `{"scheme":"http"}`}, "http"},
		{"form sent from an https page", map[string]string{"X-Forwarded-Proto": "http", "Origin": "https://docs.example"}, "proxy"},
		{"form sent from an http page", map[string]string{"Origin": "http://docs.example"}, "http"},
	} {
		r := httptest.NewRequest("POST", "/api/login", nil)
		for k, v := range c.head {
			r.Header.Set(k, v)
		}
		if got := connectionKind(r); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
		w := httptest.NewRecorder()
		if err := startSession(w, r, 0); err != nil {
			t.Fatal(err)
		}
		if got := w.Result().Cookies()[0].Secure; got != (c.want != "http") {
			t.Errorf("%s: cookie Secure = %v", c.name, got)
		}
	}
}
