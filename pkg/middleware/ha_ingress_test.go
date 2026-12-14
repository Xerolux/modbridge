package middleware

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRequireHAIngress(t *testing.T) {
	const prefix = "/api/hassio_ingress/example-token"
	const otherPrefix = "/api/hassio_ingress/other-token"
	handler := RequireHAIngress(NewSecurityMiddleware().Middleware(func(w http.ResponseWriter, r *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: "test", Value: "ok", Path: CookiePath(r), Secure: SecureCookie(r, false)})
		w.WriteHeader(http.StatusNoContent)
	}))
	tests := []struct {
		name              string
		peer, ingressPath string
		forwardedPrefix   string
		status            int
		wantCookiePath    string
	}{
		{"supervisor", "172.30.32.2:12345", prefix + "/", "", http.StatusNoContent, prefix},
		{"direct", "172.30.32.3:12345", prefix, "", http.StatusForbidden, ""},
		{"missing prefix", "172.30.32.2:12345", "", "", http.StatusBadRequest, ""},
		{"invalid prefix", "172.30.32.2:12345", prefix + "/../", "", http.StatusBadRequest, ""},
		{"forwarded prefix fallback", "172.30.32.2:12345", "", prefix, http.StatusNoContent, prefix},
		{"forwarded prefix fallback with slash", "172.30.32.2:12345", "", prefix + "/", http.StatusNoContent, prefix},
		{"invalid forwarded prefix", "172.30.32.2:12345", "", prefix + "/../", http.StatusBadRequest, ""},
		{"ingress path wins over forwarded prefix", "172.30.32.2:12345", prefix, otherPrefix, http.StatusNoContent, prefix},
		{"invalid ingress path not rescued by forwarded prefix", "172.30.32.2:12345", prefix + "/../", prefix, http.StatusBadRequest, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/", nil)
			r.RemoteAddr = tt.peer
			r.Header.Set("X-Ingress-Path", tt.ingressPath)
			r.Header.Set("X-Forwarded-Prefix", tt.forwardedPrefix)
			r.Header.Set("X-Forwarded-Proto", "https")
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			if w.Code != tt.status {
				t.Fatalf("status = %d, want %d", w.Code, tt.status)
			}
			if w.Code != http.StatusNoContent {
				return
			}
			cookies := w.Result().Cookies()
			if len(cookies) != 1 || cookies[0].Path != tt.wantCookiePath || !cookies[0].Secure {
				t.Fatalf("unexpected cookies: %v", cookies)
			}
			if w.Header().Get("X-Frame-Options") != "SAMEORIGIN" ||
				!strings.Contains(w.Header().Get("Content-Security-Policy"), "frame-ancestors 'self'") {
				t.Fatal("expected same-origin framing")
			}
		})
	}
}

// TestRequireHAIngressForwardedPrefixContext verifies that the fallback header
// also feeds the request context used by HAIngressPath.
func TestRequireHAIngressForwardedPrefixContext(t *testing.T) {
	const prefix = "/api/hassio_ingress/example-token"
	var gotPath string
	handler := RequireHAIngress(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = HAIngressPath(r)
		w.WriteHeader(http.StatusNoContent)
	}))
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.RemoteAddr = "172.30.32.2:12345"
	r.Header.Set("X-Forwarded-Prefix", prefix)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	if w.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want %d", w.Code, http.StatusNoContent)
	}
	if gotPath != prefix {
		t.Fatalf("HAIngressPath = %q, want %q", gotPath, prefix)
	}
}
