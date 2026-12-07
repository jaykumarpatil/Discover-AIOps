package server

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"github.com/discover-aiops/aiops/services/ui-dashboard/internal/config"
)

var (
	aiopsConfigScriptRe = regexp.MustCompile(`(?is)<script\b([^>]*\bid=["']aiops-config["'][^>]*)>[\s\S]*?</script>`)
	scriptOpenTagRe     = regexp.MustCompile(`(?i)<script\b([^>]*)>`)
	nonceAttrRe         = regexp.MustCompile(`(?i)\bnonce\s*=`)
)

// GenerateNonce returns a cryptographically random 128-bit base64 CSP nonce.
func GenerateNonce() (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("csp: generate nonce: %w", err)
	}
	return base64.StdEncoding.EncodeToString(buf), nil
}

// BuildCSP returns the strict dynamic Content-Security-Policy header for ui.<domain>.
func BuildCSP(baseDomain, nonce string) string {
	domain := strings.TrimSpace(baseDomain)
	if domain == "" {
		domain = config.DefaultBaseDomain
	}
	return fmt.Sprintf(
		"default-src 'self'; script-src 'nonce-%s' 'strict-dynamic'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; font-src 'self' data:; worker-src 'self' blob:; connect-src 'self'; frame-src https://code.%s https://grafana.%s; frame-ancestors 'self'; base-uri 'self'; object-src 'none'",
		nonce,
		domain,
		domain,
	)
}

// SetSecurityHeaders applies baseline hardening headers to responses.
func SetSecurityHeaders(w http.ResponseWriter) {
	h := w.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
	h.Set("Permissions-Policy", "camera=(), geolocation=(), microphone=()")
	h.Set("Cross-Origin-Opener-Policy", "same-origin-allow-popups")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
}

// RenderIndexHTML injects the live UIConfig JSON into <script id="aiops-config" type="application/json">
// and stamps nonce="<nonce>" onto every <script> tag in the embedded index.html.
func RenderIndexHTML(templateHTML string, uiCfg config.UIConfig, nonce string) (string, error) {
	rawCfg, err := json.Marshal(uiCfg)
	if err != nil {
		return "", fmt.Errorf("csp: marshal ui config: %w", err)
	}
	// Prevent premature </script> breakout and HTML comment injection inside JSON script tags.
	safeJSON := strings.ReplaceAll(string(rawCfg), "</", `<\/`)
	safeJSON = strings.ReplaceAll(safeJSON, "<!--", `<\!--`)

	rendered := templateHTML
	if aiopsConfigScriptRe.MatchString(rendered) {
		rendered = aiopsConfigScriptRe.ReplaceAllString(rendered, `<script id="aiops-config" type="application/json">`+safeJSON+`</script>`)
	} else if idx := strings.Index(strings.ToLower(rendered), "</head>"); idx >= 0 {
		tag := `<script id="aiops-config" type="application/json">` + safeJSON + `</script>`
		rendered = rendered[:idx] + tag + rendered[idx:]
	} else {
		rendered += `<script id="aiops-config" type="application/json">` + safeJSON + `</script>`
	}

	rendered = scriptOpenTagRe.ReplaceAllStringFunc(rendered, func(tag string) string {
		if nonceAttrRe.MatchString(tag) {
			return tag
		}
		return "<script nonce=\"" + nonce + "\"" + tag[len("<script"):]
	})

	return rendered, nil
}
