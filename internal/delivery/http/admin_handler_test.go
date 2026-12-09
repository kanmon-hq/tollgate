package http

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/kanmon-hq/tollgate/internal/config"
	"github.com/kanmon-hq/tollgate/internal/domain/entity"
	"github.com/kanmon-hq/tollgate/internal/domain/repository"
	"github.com/kanmon-hq/tollgate/internal/infrastructure/ratelimit"
	"github.com/kanmon-hq/tollgate/internal/usecase"
)

type fullMockKeyRepo struct {
	repository.KeyRepository
	keysByHash map[string]*entity.APIKey
	keysByID   map[string]*entity.APIKey
}

func newFullMockKeyRepo() *fullMockKeyRepo {
	return &fullMockKeyRepo{
		keysByHash: make(map[string]*entity.APIKey),
		keysByID:   make(map[string]*entity.APIKey),
	}
}

func (m *fullMockKeyRepo) PutKey(ctx context.Context, key *entity.APIKey) error {
	m.keysByHash[key.GetHash()] = key
	m.keysByID[key.KeyID] = key
	return nil
}

func (m *fullMockKeyRepo) GetKeyByHash(ctx context.Context, keyHash string) (*entity.APIKey, error) {
	return m.keysByHash[keyHash], nil
}

func (m *fullMockKeyRepo) GetKeyByID(ctx context.Context, keyID string) (*entity.APIKey, error) {
	return m.keysByID[keyID], nil
}

func (m *fullMockKeyRepo) ListKeysByTenant(ctx context.Context, tenantID string) ([]*entity.APIKey, error) {
	var list []*entity.APIKey
	for _, k := range m.keysByHash {
		if tenantID == "" || k.TenantID == tenantID {
			list = append(list, k)
		}
	}
	return list, nil
}

func (m *fullMockKeyRepo) ListKeys(ctx context.Context, params entity.ListKeysParams) (*entity.ListKeysResult, error) {
	keys, err := m.ListKeysByTenant(ctx, params.TenantID)
	if err != nil {
		return nil, err
	}
	limit := params.Limit
	if limit <= 0 {
		limit = 50
	}
	var nextCursor string
	if len(keys) > limit {
		nextCursor = "dummy_next"
		keys = keys[:limit]
	}
	return &entity.ListKeysResult{
		Keys:       keys,
		NextCursor: nextCursor,
	}, nil
}

func (m *fullMockKeyRepo) UpdateKeyStatus(ctx context.Context, keyHash string, status entity.KeyStatus, isActive bool) error {
	if k, ok := m.keysByHash[keyHash]; ok {
		k.Status = status
		k.IsActive = isActive
	}
	return nil
}

func (m *fullMockKeyRepo) UpdateKeySettings(ctx context.Context, keyHash string, input entity.UpdateKeyInput) (*entity.APIKey, error) {
	k, ok := m.keysByHash[keyHash]
	if !ok {
		return nil, nil
	}
	if input.Name != nil {
		k.Name = *input.Name
	}
	if input.AllowSelfRotate != nil {
		k.AllowSelfRotate = *input.AllowSelfRotate
	}
	if input.ExpiresAt != nil {
		if *input.ExpiresAt > 0 {
			exp := *input.ExpiresAt
			k.ExpiresAt = &exp
		} else {
			k.ExpiresAt = nil
		}
	}
	if input.TTLSeconds != nil {
		if *input.TTLSeconds > 0 {
			k.TTLSeconds = *input.TTLSeconds
		} else {
			k.TTLSeconds = 0
		}
	}
	return k, nil
}

func (m *fullMockKeyRepo) RotateKey(ctx context.Context, params entity.RotateKeyParams) (*entity.APIKey, error) {
	oldK, ok := m.keysByHash[params.OldKeyHash]
	if !ok {
		return nil, nil
	}
	oldK.Status = entity.StatusRotating
	oldK.Rotation = &entity.RotationMeta{
		OldKeyHash:           params.OldKeyHash,
		GracePeriodExpiresAt: params.GracePeriodExpiresAt,
	}
	newK := *oldK
	newK.PK = "KEY#" + params.NewKeyHash
	if params.NewKeyID != "" {
		newK.KeyID = params.NewKeyID
	}
	newK.KeyPrefix = params.NewKeyPrefix
	newK.Status = entity.StatusActive
	newK.IsActive = true
	newK.Rotation = nil
	if params.UpdateExpires {
		newK.ExpiresAt = params.NewExpiresAt
		newK.TTLSeconds = params.NewTTLSeconds
	}
	m.keysByHash[params.NewKeyHash] = &newK
	m.keysByID[newK.KeyID] = &newK
	return &newK, nil
}

func (m *fullMockKeyRepo) DeleteKey(ctx context.Context, keyHash string) error {
	if k, ok := m.keysByHash[keyHash]; ok {
		delete(m.keysByID, k.KeyID)
		delete(m.keysByHash, keyHash)
	}
	return nil
}

func (m *fullMockKeyRepo) IncrementMonthlyUsage(ctx context.Context, keyHash string, month string, increment int64) (int64, error) {
	return increment, nil
}

func (m *fullMockKeyRepo) UpdateLastUsedAt(ctx context.Context, keyHash string, lastUsed time.Time) error {
	return nil
}

func (m *fullMockKeyRepo) Ping(ctx context.Context) error {
	return nil
}

func (m *fullMockKeyRepo) GetStats(ctx context.Context, tenantID, serviceID string) (*entity.KeyStats, error) {
	stats := &entity.KeyStats{}
	for _, k := range m.keysByHash {
		if (tenantID == "" || k.TenantID == tenantID) && (serviceID == "" || k.ServiceID == serviceID) {
			stats.TotalKeys++
			if k.Status == entity.StatusActive {
				stats.ActiveKeys++
			} else if k.Status == entity.StatusRotating {
				stats.RotatingKeys++
			}
			stats.TotalMonthlyUsage += k.CurrentMonthUsage
		}
	}
	return stats, nil
}

func (m *fullMockKeyRepo) RevokeKeysByTenantID(ctx context.Context, tenantID string) (int, error) {
	count := 0
	for _, k := range m.keysByHash {
		if k.TenantID == tenantID {
			if k.Status != entity.StatusRevoked || k.IsActive {
				k.Status = entity.StatusRevoked
				k.IsActive = false
				count++
			}
		}
	}
	return count, nil
}



const testHashSecret = "test-api-key-hash-secret"

func mustHashKey(t *testing.T, rawKey string) string {
	t.Helper()
	hash, err := usecase.HashKey(rawKey, testHashSecret)
	if err != nil {
		t.Fatalf("HashKey failed: %v", err)
	}
	return hash
}

func TestAdminAPI_FullOperations(t *testing.T) {
	repo := newFullMockKeyRepo()
	keyUsecase := usecase.NewKeyUsecase(repo, testHashSecret)
	inMemLimiter := ratelimit.NewInMemoryRateLimiter(time.Minute)
	defer inMemLimiter.Stop()
	verifyUsecase := usecase.NewVerifyUsecase(repo, inMemLimiter, testHashSecret)

	adminKey := "test-secret-123"
	cfg := &config.Config{
		AdminAPIKey: adminKey,
		OpenAPIPath: "/openapi.json",
		DocsPath:    "/docs",
	}
	router := NewRouter(cfg, keyUsecase, verifyUsecase, repo, nil)

	// 1. POST /v1/admin/keys (Create Key)
	createReqBody, _ := json.Marshal(entity.CreateKeyInput{
		Name:      "Test App Key",
		TenantID:  "tenant-alpha",
		ServiceID: "svc-alpha",
		Scopes:    []string{"llm:*"},
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/admin/keys", bytes.NewReader(createReqBody))
	req.Header.Set("Authorization", "Bearer "+adminKey)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("CreateKey expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var createResp entity.CreateKeyOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &createResp); err != nil {
		t.Fatalf("failed to decode response: %v", err)
	}
	keyID := createResp.KeyID
	rawKey := createResp.RawKey

	// 2. GET /v1/admin/keys?tenant_id=tenant-alpha (List Keys by Tenant)
	req = httptest.NewRequest(http.MethodGet, "/v1/admin/keys?tenant_id=tenant-alpha", nil)
	req.Header.Set("Authorization", "Bearer "+adminKey)
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("ListKeys expected 200, got %d", rec.Code)
	}

	// 2.1. GET /v1/admin/keys without tenant_id (List All Keys)
	req = httptest.NewRequest(http.MethodGet, "/v1/admin/keys", nil)
	req.Header.Set("Authorization", "Bearer "+adminKey)
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("ListKeys without tenant_id expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var allKeysResp struct {
		Keys []*entity.APIKey `json:"keys"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &allKeysResp); err != nil || len(allKeysResp.Keys) == 0 {
		t.Fatalf("expected non-empty keys when listing without tenant_id, got %v", allKeysResp.Keys)
	}

	// 3. GET /v1/admin/keys/{key_id} (Get Key)
	req = httptest.NewRequest(http.MethodGet, "/v1/admin/keys/"+keyID, nil)
	req.Header.Set("Authorization", "Bearer "+adminKey)
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GetKey expected 200, got %d", rec.Code)
	}

	// 4. PATCH /v1/admin/keys/{key_id} (Update Key)
	newName := "Renamed Key"
	updateReqBody, _ := json.Marshal(entity.UpdateKeyInput{Name: &newName})
	req = httptest.NewRequest(http.MethodPatch, "/v1/admin/keys/"+keyID, bytes.NewReader(updateReqBody))
	req.Header.Set("Authorization", "Bearer "+adminKey)
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("UpdateKey expected 200, got %d", rec.Code)
	}

	// 5. POST /v1/admin/keys/{key_id}/suspend
	req = httptest.NewRequest(http.MethodPost, "/v1/admin/keys/"+keyID+"/suspend", nil)
	req.Header.Set("Authorization", "Bearer "+adminKey)
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("SuspendKey expected 200, got %d", rec.Code)
	}

	// 6. POST /v1/admin/keys/{key_id}/resume
	req = httptest.NewRequest(http.MethodPost, "/v1/admin/keys/"+keyID+"/resume", nil)
	req.Header.Set("Authorization", "Bearer "+adminKey)
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("ResumeKey expected 200, got %d", rec.Code)
	}

	// 7. POST /v1/admin/keys/{key_id}/rotate
	rotateBody, _ := json.Marshal(entity.RotateKeyInput{GracePeriodHours: 24})
	req = httptest.NewRequest(http.MethodPost, "/v1/admin/keys/"+keyID+"/rotate", bytes.NewReader(rotateBody))
	req.Header.Set("Authorization", "Bearer "+adminKey)
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("RotateKey expected 200, got %d", rec.Code)
	}
	var rotateResp entity.RotateKeyOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &rotateResp); err != nil {
		t.Fatalf("failed to decode rotate response: %v", err)
	}
	if rotateResp.KeyID == "" || rotateResp.KeyID == keyID {
		t.Fatalf("expected distinct new key_id on rotate, got %q (old=%q)", rotateResp.KeyID, keyID)
	}

	// rotating 状態の旧キーに対する再ローテーションは 409 Conflict
	req = httptest.NewRequest(http.MethodPost, "/v1/admin/keys/"+keyID+"/rotate", bytes.NewReader(rotateBody))
	req.Header.Set("Authorization", "Bearer "+adminKey)
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict {
		t.Fatalf("re-rotating old rotating key expected 409, got %d: %s", rec.Code, rec.Body.String())
	}

	// 8. POST /v1/admin/verify (Verify Key)
	verifyBody, _ := json.Marshal(entity.VerifyKeyInput{
		RawKey:        rawKey,
		RequiredScope: "llm:generate",
	})
	req = httptest.NewRequest(http.MethodPost, "/v1/admin/verify", bytes.NewReader(verifyBody))
	req.Header.Set("Authorization", "Bearer "+adminKey)
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("VerifyKey expected 200, got %d", rec.Code)
	}

	// 9. DELETE /v1/admin/keys/{key_id} (旧キーを削除しても新キーは active で残ること)
	req = httptest.NewRequest(http.MethodDelete, "/v1/admin/keys/"+keyID, nil)
	req.Header.Set("Authorization", "Bearer "+adminKey)
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("DeleteKey expected 200, got %d", rec.Code)
	}

	req = httptest.NewRequest(http.MethodGet, "/v1/admin/keys/"+rotateResp.KeyID, nil)
	req.Header.Set("Authorization", "Bearer "+adminKey)
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET new rotated key after deleting old key expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var activeNewKey entity.APIKey
	if err := json.Unmarshal(rec.Body.Bytes(), &activeNewKey); err != nil {
		t.Fatalf("decode active new key: %v", err)
	}
	if activeNewKey.Status != entity.StatusActive || !activeNewKey.IsActive {
		t.Fatalf("expected new rotated key to remain active, got %+v", activeNewKey)
	}

	// 10. GET /openapi.json & /docs & /metrics
	for _, path := range []string{"/openapi.json", "/docs", "/metrics"} {
		req = httptest.NewRequest(http.MethodGet, path, nil)
		rec = httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Errorf("Path %s expected 200, got %d", path, rec.Code)
		}
	}

	// 11. Error Paths for Key Handlers
	t.Run("CreateKey validation error (missing service_id)", func(t *testing.T) {
		badBody, _ := json.Marshal(entity.CreateKeyInput{Name: "Missing Service"})
		req := httptest.NewRequest(http.MethodPost, "/v1/admin/keys", bytes.NewReader(badBody))
		req.Header.Set("Authorization", "Bearer "+adminKey)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("expected 400 Bad Request, got %d", rec.Code)
		}
	})

	t.Run("GetKey 404 not found", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/v1/admin/keys/non-existent-uuid", nil)
		req.Header.Set("Authorization", "Bearer "+adminKey)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Errorf("expected 404 Not Found, got %d", rec.Code)
		}
	})

	t.Run("UpdateKey 500 error on missing key", func(t *testing.T) {
		newName := "abc"
		body, _ := json.Marshal(entity.UpdateKeyInput{Name: &newName})
		req := httptest.NewRequest(http.MethodPatch, "/v1/admin/keys/non-existent-uuid", bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+adminKey)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusInternalServerError {
			t.Errorf("expected 500 on update non-existent, got %d", rec.Code)
		}
	})

	t.Run("SuspendKey 500 error on missing key", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/v1/admin/keys/non-existent-uuid/suspend", nil)
		req.Header.Set("Authorization", "Bearer "+adminKey)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusInternalServerError {
			t.Errorf("expected 500 on suspend non-existent, got %d", rec.Code)
		}
	})

	t.Run("ResumeKey 500 error on missing key", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/v1/admin/keys/non-existent-uuid/resume", nil)
		req.Header.Set("Authorization", "Bearer "+adminKey)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusInternalServerError {
			t.Errorf("expected 500 on resume non-existent, got %d", rec.Code)
		}
	})

	t.Run("RotateKey 500 error on missing key", func(t *testing.T) {
		rotateBody, _ := json.Marshal(entity.RotateKeyInput{GracePeriodHours: 24})
		req := httptest.NewRequest(http.MethodPost, "/v1/admin/keys/non-existent-uuid/rotate", bytes.NewReader(rotateBody))
		req.Header.Set("Authorization", "Bearer "+adminKey)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusInternalServerError {
			t.Errorf("expected 500 on rotate non-existent, got %d", rec.Code)
		}
	})

	t.Run("DeleteKey 500 error on missing key", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodDelete, "/v1/admin/keys/non-existent-uuid", nil)
		req.Header.Set("Authorization", "Bearer "+adminKey)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusInternalServerError {
			t.Errorf("expected 500 on delete non-existent, got %d", rec.Code)
		}
	})

	t.Run("GetStats success", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/v1/admin/stats", nil)
		req.Header.Set("Authorization", "Bearer "+adminKey)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200 OK on getStats, got %d", rec.Code)
		}

		var stats entity.KeyStats
		if err := json.Unmarshal(rec.Body.Bytes(), &stats); err != nil {
			t.Fatalf("failed to decode stats: %v", err)
		}
		if stats.TotalKeys < 1 {
			t.Errorf("expected at least 1 total key, got %d", stats.TotalKeys)
		}
	})

	t.Run("RevokeTenantKeys success and idempotency (T-4, C-4)", func(t *testing.T) {
		targetTenant := "tenant-cancellation-test"

		// 2件のキーを作成
		for i := 1; i <= 2; i++ {
			createBody, _ := json.Marshal(entity.CreateKeyInput{
				Name:      "Cancel Test Key",
				TenantID:  targetTenant,
				ServiceID: "billing",
				Scopes:    []string{"billing:read"},
			})
			req := httptest.NewRequest(http.MethodPost, "/v1/admin/keys", bytes.NewReader(createBody))
			req.Header.Set("Authorization", "Bearer "+adminKey)
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("failed to create key for cancel test: %d", rec.Code)
			}
		}

		// 1回目の解約一括失効呼び出し
		revokeReq := httptest.NewRequest(http.MethodPost, "/v1/admin/tenants/"+targetTenant+"/revoke", nil)
		revokeReq.Header.Set("Authorization", "Bearer "+adminKey)
		revokeRec := httptest.NewRecorder()
		router.ServeHTTP(revokeRec, revokeReq)

		if revokeRec.Code != http.StatusOK {
			t.Fatalf("expected 200 OK on revokeTenantKeys, got %d (body: %s)", revokeRec.Code, revokeRec.Body.String())
		}

		var out entity.RevokeTenantKeysOutput
		if err := json.Unmarshal(revokeRec.Body.Bytes(), &out); err != nil {
			t.Fatalf("failed to decode revoke output: %v", err)
		}
		if out.TenantID != targetTenant {
			t.Errorf("expected TenantID %q, got %q", targetTenant, out.TenantID)
		}
		if out.RevokedCount != 2 {
			t.Errorf("expected 2 revoked keys, got %d", out.RevokedCount)
		}
		if out.Status != "revoked" {
			t.Errorf("expected status 'revoked', got %q", out.Status)
		}

		// 2回目の解約一括失効呼び出し (冪等性テスト: 既に失効済みでも 200 OK)
		revokeRec2 := httptest.NewRecorder()
		router.ServeHTTP(revokeRec2, revokeReq)

		if revokeRec2.Code != http.StatusOK {
			t.Fatalf("expected 200 OK on idempotent revokeTenantKeys, got %d", revokeRec2.Code)
		}
		var out2 entity.RevokeTenantKeysOutput
		if err := json.Unmarshal(revokeRec2.Body.Bytes(), &out2); err != nil {
			t.Fatalf("failed to decode revoke output 2: %v", err)
		}
		if out2.RevokedCount != 0 {
			t.Errorf("expected 0 revoked keys on retry, got %d", out2.RevokedCount)
		}
	})
}

