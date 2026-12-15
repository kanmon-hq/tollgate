package http

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/kanmon-hq/tollgate/internal/config"
)

func TestAdminAuthAcceptsXAdminSecretFallback(t *testing.T) {
	cfg := &config.Config{
		AdminAPIKey:        "primary-admin-key",
		CORSAllowedOrigins: []string{"http://localhost:5173"},
	}
	router := NewRouter(cfg, nil, nil, nil, nil)

	// 1. X-Admin-Secret with valid key passes admin auth
	reqOK := httptest.NewRequest(http.MethodGet, "/v1/admin/scopes", nil)
	reqOK.Header.Set("X-Admin-Secret", "primary-admin-key")
	recOK := httptest.NewRecorder()
	router.ServeHTTP(recOK, reqOK)
	if recOK.Code != http.StatusOK {
		t.Fatalf("expected 200 with valid X-Admin-Secret, got %d", recOK.Code)
	}

	// 2. X-Admin-Secret with invalid key returns 401
	reqBad := httptest.NewRequest(http.MethodGet, "/v1/admin/scopes", nil)
	reqBad.Header.Set("X-Admin-Secret", "wrong-key")
	recBad := httptest.NewRecorder()
	router.ServeHTTP(recBad, reqBad)
	if recBad.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 with invalid X-Admin-Secret, got %d", recBad.Code)
	}

	// 3. CORS preflight includes X-User-ID
	reqOpt := httptest.NewRequest(http.MethodOptions, "/v1/admin/scopes", nil)
	reqOpt.Header.Set("Origin", "http://localhost:5173")
	reqOpt.Header.Set("Access-Control-Request-Method", "GET")
	recOpt := httptest.NewRecorder()
	router.ServeHTTP(recOpt, reqOpt)
	if recOpt.Code != http.StatusNoContent {
		t.Fatalf("expected 204 for allowed CORS preflight, got %d", recOpt.Code)
	}
	allowHeaders := recOpt.Header().Get("Access-Control-Allow-Headers")
	if allowHeaders == "" || allowHeaders != "Content-Type, Authorization, X-Admin-Secret, X-Tenant-ID, X-Service-ID, X-User-ID" {
		t.Fatalf("unexpected Access-Control-Allow-Headers: %q", allowHeaders)
	}
}
