package http

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/kanmon-hq/tollgate/internal/config"
	"github.com/kanmon-hq/tollgate/internal/domain/entity"
	"github.com/kanmon-hq/tollgate/internal/domain/repository"
)

type stubPingRepo struct {
	repository.KeyRepository
}

func (s *stubPingRepo) Ping(ctx context.Context) error { return nil }
func (s *stubPingRepo) PutKey(ctx context.Context, key *entity.APIKey) error {
	return nil
}

func TestHealthProbesReturn503DuringGracefulShutdown(t *testing.T) {
	state := NewHealthState()
	router := NewRouter(&config.Config{}, nil, nil, &stubPingRepo{}, nil, state)

	// 1. Before shutdown: /livez, /readyz, /healthz are 200
	for _, path := range []string{"/livez", "/readyz", "/healthz"} {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200 on %s before shutdown, got %d", path, rec.Code)
		}
	}

	// 2. During shutdown: /livez remains 200, /readyz and /healthz return 503
	state.SetShuttingDown(true)

	recLive := httptest.NewRecorder()
	router.ServeHTTP(recLive, httptest.NewRequest(http.MethodGet, "/livez", nil))
	if recLive.Code != http.StatusOK {
		t.Fatalf("expected /livez 200 during shutdown, got %d", recLive.Code)
	}

	for _, path := range []string{"/readyz", "/healthz"} {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("expected 503 on %s during shutdown, got %d", path, rec.Code)
		}
	}
}
