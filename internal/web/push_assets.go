package web

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"log/slog"
	"net/http"
	"time"
)

// serviceWorkerPath is where the browser fetches the service worker. A
// service worker only controls pages under its own path, so it must sit at
// the site root and not under /static/.
const serviceWorkerPath = "/sw.js"

// manifestPath is the web app manifest.
const manifestPath = "/manifest.webmanifest"

// handleServiceWorker serves the service worker script. Its URL is fixed, so
// the response cannot be cached for long like the hashed static files; no-cache
// makes the browser ask again each time, which is also how it notices a new
// version of the script.
func (s *Server) handleServiceWorker(w http.ResponseWriter, r *http.Request) {
	script, err := fs.ReadFile(assets, "sw.js")
	if err != nil {
		s.serverError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-cache")
	// ServeContent picks the JavaScript content type from the name.
	http.ServeContent(w, r, "sw.js", time.Time{}, bytes.NewReader(script))
}

// handleManifest writes the web app manifest. It is a handler rather than a
// static file because the name comes from the forum settings, and the icon
// URLs carry the content hash of the icon files. Browsers fetch the manifest
// without the member's session and on the login page, so it is public.
func (s *Server) handleManifest(w http.ResponseWriter, r *http.Request) {
	settings, err := s.db.Settings(r.Context())
	if err != nil {
		s.serverError(w, err)
		return
	}

	icons := make([]map[string]string, 0, 2)
	for _, icon := range []struct {
		file  string
		sizes string
		kind  string
	}{
		{file: "apple-touch-icon.png", sizes: "180x180", kind: "image/png"},
		{file: "favicon.svg", sizes: "any", kind: "image/svg+xml"},
	} {
		url, err := s.staticAssets.URL(icon.file)
		if err != nil {
			s.serverError(w, err)
			return
		}
		icons = append(icons, map[string]string{
			"src":     url,
			"sizes":   icon.sizes,
			"type":    icon.kind,
			"purpose": "any",
		})
	}

	w.Header().Set("Content-Type", "application/manifest+json")
	if err := json.NewEncoder(w).Encode(map[string]any{
		"name":       settings.ForumName,
		"short_name": settings.ForumName,
		"start_url":  "/",
		"display":    "standalone",
		"icons":      icons,
	}); err != nil {
		slog.Error("write manifest", "error", err)
	}
}
