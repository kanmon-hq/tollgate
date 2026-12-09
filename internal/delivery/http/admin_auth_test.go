package http

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/kanmon-hq/tollgate/internal/config"
	"github.com/kanmon-hq/tollgate/internal/infrastructure/ratelimit"
	"github.com/kanmon-hq/tollgate/internal/usecase"
)

func setupAdminAuthTestRouter(t *testing.T, adminKey, previousKey string) http.Handler {
	t.Helper()
	repo := newFullMockKeyRepo()
	keyUsecase := usecase.NewKeyUsecase(repo, testHashSecret)
	limiter := ratelimit.NewInMemoryRateLimiter(time.Minute)
	t.Cleanup(limiter.Stop)
	verifyUsecase := usecase.NewVerifyUsecase(repo, limiter, testHashSecret)

	cfg := &config.Config{
		AdminAPIKey:         adminKey,
		AdminAPIKeyPrevious: previousKey,
	}
	return NewRouter(cfg, keyUsecase, verifyUsecase, repo, nil)
}

func assertAdminRequestStatus(t *testing.T, router http.Handler, bearer string, wantCode int) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/v1/admin/keys", nil)
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != wantCode {
		t.Errorf("GET /v1/admin/keys with bearer %q = %d, want %d (body: %s)", bearer, rec.Code, wantCode, rec.Body.String())
	}
}

func TestAdminAuth_RotationAndMultiKey(t *testing.T) {
	t.Run("unconfigured admin key rejects all", func(t *testing.T) {
		router := setupAdminAuthTestRouter(t, "", "")
		assertAdminRequestStatus(t, router, "", http.StatusUnauthorized)
		assertAdminRequestStatus(t, router, "any-key", http.StatusUnauthorized)
	})

	t.Run("single admin key", func(t *testing.T) {
		router := setupAdminAuthTestRouter(t, "primary-secret", "")
		assertAdminRequestStatus(t, router, "primary-secret", http.StatusOK)
		assertAdminRequestStatus(t, router, "wrong-secret", http.StatusUnauthorized)
		assertAdminRequestStatus(t, router, "", http.StatusUnauthorized)
	})

	t.Run("primary and previous admin keys during rotation", func(t *testing.T) {
		router := setupAdminAuthTestRouter(t, "new-secret-v2", "old-secret-v1")
		assertAdminRequestStatus(t, router, "new-secret-v2", http.StatusOK)
		assertAdminRequestStatus(t, router, "old-secret-v1", http.StatusOK)
		assertAdminRequestStatus(t, router, "unrelated-secret", http.StatusUnauthorized)
	})

	t.Run("comma-separated multiple admin keys", func(t *testing.T) {
		router := setupAdminAuthTestRouter(t, "secret-a, secret-b", "")
		assertAdminRequestStatus(t, router, "secret-a", http.StatusOK)
		assertAdminRequestStatus(t, router, "secret-b", http.StatusOK)
		assertAdminRequestStatus(t, router, "secret-c", http.StatusUnauthorized)
	})
}
