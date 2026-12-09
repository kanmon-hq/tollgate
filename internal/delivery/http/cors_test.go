package http

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/kanmon-hq/tollgate/internal/config"
	"github.com/kanmon-hq/tollgate/internal/infrastructure/ratelimit"
	"github.com/kanmon-hq/tollgate/internal/usecase"
)

func setupCORSTestRouter(t *testing.T, allowedOrigins []string) http.Handler {
	t.Helper()
	repo := newFullMockKeyRepo()
	keyUsecase := usecase.NewKeyUsecase(repo, testHashSecret)
	limiter := ratelimit.NewInMemoryRateLimiter(time.Minute)
	t.Cleanup(limiter.Stop)
	verifyUsecase := usecase.NewVerifyUsecase(repo, limiter, testHashSecret)

	cfg := &config.Config{
		AdminAPIKey:        "test-admin-key",
		CORSAllowedOrigins: allowedOrigins,
	}
	return NewRouter(cfg, keyUsecase, verifyUsecase, repo, nil)
}

func TestCORS_DisabledByDefault(t *testing.T) {
	router := setupCORSTestRouter(t, nil)

	req := httptest.NewRequest(http.MethodGet, "/livez", nil)
	req.Header.Set("Origin", "http://localhost:5173")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d", rec.Code)
	}
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Errorf("expected no Access-Control-Allow-Origin header when CORS is disabled, got %q", got)
	}

	preflight := httptest.NewRequest(http.MethodOptions, "/v1/admin/keys", nil)
	preflight.Header.Set("Origin", "http://localhost:5173")
	preflight.Header.Set("Access-Control-Request-Method", "POST")
	preflightRec := httptest.NewRecorder()
	router.ServeHTTP(preflightRec, preflight)

	if got := preflightRec.Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Errorf("expected no Access-Control-Allow-Origin on preflight when CORS is disabled, got %q", got)
	}
}

func TestCORS_Allowlist(t *testing.T) {
	router := setupCORSTestRouter(t, []string{"http://localhost:5173", "https://admin.example.com"})

	t.Run("allowed origin simple request", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/livez", nil)
		req.Header.Set("Origin", "http://localhost:5173")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200 OK, got %d", rec.Code)
		}
		if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "http://localhost:5173" {
			t.Errorf("expected Allow-Origin http://localhost:5173, got %q", got)
		}
		if vary := rec.Header().Values("Vary"); !slices.Contains(vary, "Origin") {
			t.Errorf("expected Vary to include Origin, got %v", vary)
		}
	})

	t.Run("allowed origin preflight request", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodOptions, "/v1/admin/keys", nil)
		req.Header.Set("Origin", "https://admin.example.com")
		req.Header.Set("Access-Control-Request-Method", "POST")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != http.StatusNoContent {
			t.Fatalf("expected 204 No Content, got %d", rec.Code)
		}
		if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "https://admin.example.com" {
			t.Errorf("expected Allow-Origin https://admin.example.com, got %q", got)
		}
		vary := rec.Header().Values("Vary")
		for _, expected := range []string{"Origin", "Access-Control-Request-Method", "Access-Control-Request-Headers"} {
			if !slices.Contains(vary, expected) {
				t.Errorf("expected Vary to include %q, got %v", expected, vary)
			}
		}
	})

	t.Run("disallowed origin simple request omits CORS header", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/livez", nil)
		req.Header.Set("Origin", "https://evil.example.com")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200 OK, got %d", rec.Code)
		}
		if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "" {
			t.Errorf("expected empty Allow-Origin for disallowed origin, got %q", got)
		}
		if vary := rec.Header().Values("Vary"); !slices.Contains(vary, "Origin") {
			t.Errorf("expected Vary to include Origin, got %v", vary)
		}
	})

	t.Run("disallowed origin preflight request returns 403", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodOptions, "/v1/admin/keys", nil)
		req.Header.Set("Origin", "https://evil.example.com")
		req.Header.Set("Access-Control-Request-Method", "POST")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != http.StatusForbidden {
			t.Fatalf("expected 403 Forbidden for disallowed preflight, got %d", rec.Code)
		}
		if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "" {
			t.Errorf("expected empty Allow-Origin for disallowed preflight, got %q", got)
		}
	})
}

func TestCORS_Wildcard(t *testing.T) {
	router := setupCORSTestRouter(t, []string{"*"})

	req := httptest.NewRequest(http.MethodGet, "/livez", nil)
	req.Header.Set("Origin", "https://any.example.com")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d", rec.Code)
	}
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "*" {
		t.Errorf("expected Allow-Origin *, got %q", got)
	}

	preflight := httptest.NewRequest(http.MethodOptions, "/v1/admin/keys", nil)
	preflight.Header.Set("Origin", "https://any.example.com")
	preflight.Header.Set("Access-Control-Request-Method", "GET")
	preflightRec := httptest.NewRecorder()
	router.ServeHTTP(preflightRec, preflight)

	if preflightRec.Code != http.StatusNoContent {
		t.Fatalf("expected 204 No Content, got %d", preflightRec.Code)
	}
	if got := preflightRec.Header().Get("Access-Control-Allow-Origin"); got != "*" {
		t.Errorf("expected Allow-Origin * on preflight, got %q", got)
	}
}
