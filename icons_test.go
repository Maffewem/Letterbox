package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestIconsNeedNoSignIn(t *testing.T) {
	anon, _, _ := household(t)
	for path, name := range iconPaths {
		w := send(anon, "GET", path, nil)
		if w.Code != 200 || w.Header().Get("Content-Type") != iconTypes[name] || w.Body.Len() == 0 {
			t.Errorf("%s: %d %s", path, w.Code, w.Header().Get("Content-Type"))
		}
	}
	for _, path := range []string{"/icons/", "/icons/other.png", "/icons/../api/documents", "/api/documents"} {
		if w := send(anon, "GET", path, nil); w.Code == 200 {
			t.Errorf("%s is open without signing in", path)
		}
	}
	var man struct{ Icons []struct{ Src string } }
	if err := json.Unmarshal(send(anon, "GET", "/icons/manifest.webmanifest", nil).Body.Bytes(), &man); err != nil || len(man.Icons) == 0 {
		t.Fatal(err, man)
	}
	page := string(indexHTML)
	for _, i := range man.Icons {
		if iconPaths[i.Src] == "" {
			t.Error("manifest names a missing icon:", i.Src)
		}
	}
	for _, p := range strings.Split(page, `href="/icons/`)[1:] {
		if name, _, _ := strings.Cut(p, `"`); iconTypes[name] == "" {
			t.Error("page names a missing icon:", name)
		}
	}
}
