package main

// The browser-tab and Home Screen icons. They are the same for everyone and are needed on the
// sign-in page, so they are open to people who have not signed in.

import (
	"embed"
	"net/http"
)

//go:embed static/icons
var iconFiles embed.FS

// iconTypes lists every icon file, by name. Only these are served.
var iconTypes = map[string]string{
	"icon.svg":             "image/svg+xml",
	"icon-48.png":          "image/png",
	"icon-192.png":         "image/png",
	"icon-512.png":         "image/png",
	"maskable-512.png":     "image/png",
	"apple-touch-icon.png": "image/png",
	"manifest.webmanifest": "application/manifest+json",
}

// iconPaths maps each address to its file, including the two that browsers ask for unprompted.
var iconPaths = func() map[string]string {
	p := map[string]string{"/favicon.ico": "icon-48.png", "/apple-touch-icon.png": "apple-touch-icon.png"}
	for name := range iconTypes {
		p["/icons/"+name] = name
	}
	return p
}()

func iconRoutes(m *http.ServeMux) {
	for path, name := range iconPaths {
		b, err := iconFiles.ReadFile("static/icons/" + name)
		if err != nil {
			panic(err) // built in, so this can only be a mistake in iconTypes
		}
		m.HandleFunc("GET "+path, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", iconTypes[name])
			w.Header().Set("Cache-Control", "public, max-age=86400")
			_, _ = w.Write(b)
		})
	}
}
