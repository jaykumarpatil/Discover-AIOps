package server

import (
	"io/fs"
	"mime"
	"net/http"
	"path"
	"path/filepath"
	"strings"
)

// IsSPARoute reports whether cleanPath matches one of the 11 canonical frontend SPA routes
// defined in 02-ui-ux-spec.md §2.1:
//   /, /repos/{owner}/{repo}/pipeline, /repos/{owner}/{repo}/logs (and /repos/*),
//   /dev, /stage, /prod, /code, /grafana, /incidents, /reports, /evals.
func IsSPARoute(cleanPath string) bool {
	p := cleanPath
	if p == "" || p == "/" {
		return true
	}
	switch p {
	case "/dev", "/stage", "/prod", "/code", "/grafana", "/incidents", "/reports", "/evals":
		return true
	}
	if strings.HasPrefix(p, "/repos/") && !strings.Contains(path.Base(p), ".") {
		return true
	}
	return false
}

func (s *Server) handleSPA(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeError(w, r, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "Method not allowed for UI route.", nil, false)
		return
	}

	cleanPath := path.Clean("/" + r.URL.Path)

	// First check if a static asset exists in embedded web/dist (excluding index.html itself,
	// which MUST always go through dynamic nonce + aiops-config rendering).
	if cleanPath != "/" && cleanPath != "/index.html" && s.distFS != nil {
		rel := strings.TrimPrefix(cleanPath, "/")
		if info, err := fs.Stat(s.distFS, rel); err == nil && !info.IsDir() {
			s.serveStaticAsset(w, r, rel)
			return
		}
	}

	if cleanPath == "/index.html" || IsSPARoute(cleanPath) {
		s.serveIndexHTML(w, r)
		return
	}

	writeError(w, r, http.StatusNotFound, "NOT_FOUND", "Resource not found.", map[string]any{"path": cleanPath}, false)
}

func (s *Server) serveStaticAsset(w http.ResponseWriter, r *http.Request, relPath string) {
	data, err := fs.ReadFile(s.distFS, relPath)
	if err != nil {
		writeError(w, r, http.StatusNotFound, "ASSET_NOT_FOUND", "Static asset not found.", nil, false)
		return
	}

	SetSecurityHeaders(w)
	if ct := mime.TypeByExtension(filepath.Ext(relPath)); ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	if strings.HasPrefix(relPath, "chunks/") || strings.HasPrefix(relPath, "assets/") {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		w.Header().Set("Cache-Control", "public, max-age=300")
	}
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(data)
	}
}

func (s *Server) serveIndexHTML(w http.ResponseWriter, r *http.Request) {
	nonce, err := GenerateNonce()
	if err != nil {
		writeError(w, r, http.StatusInternalServerError, "NONCE_ERROR", "Failed to generate CSP nonce.", nil, true)
		return
	}

	uiCfg := s.buildUIConfigForRequest(r)
	htmlOut, err := RenderIndexHTML(s.indexHTML, uiCfg, nonce)
	if err != nil {
		writeError(w, r, http.StatusInternalServerError, "RENDER_ERROR", "Failed to render UI shell.", nil, false)
		return
	}

	SetSecurityHeaders(w)
	w.Header().Set("Content-Security-Policy", BuildCSP(s.cfg.BaseDomain, nonce))
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write([]byte(htmlOut))
	}
}
