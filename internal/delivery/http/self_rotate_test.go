package http

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/kanmon-hq/tollgate/internal/config"
	"github.com/kanmon-hq/tollgate/internal/domain/entity"
	"github.com/kanmon-hq/tollgate/internal/infrastructure/ratelimit"
	"github.com/kanmon-hq/tollgate/internal/usecase"
)

func TestSelfRotateEndpoint(t *testing.T) {
	repo := newFullMockKeyRepo()
	keyUsecase := usecase.NewKeyUsecase(repo, testHashSecret)
	limiter := ratelimit.NewInMemoryRateLimiter(time.Minute)
	defer limiter.Stop()
	verifyUsecase := usecase.NewVerifyUsecase(repo, limiter, testHashSecret)

	// proxyHandler あり構成でも /v1/keys/self/rotate がプロキシへ流れないことを併せて検証する
	upstreamCalled := false
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalled = true
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	routes := []*config.RouteConfig{
		{Prefix: "/llm", Target: upstream.URL, Scope: "llm:*", StripPrefix: true},
	}
	proxyHandler, err := NewMultiTargetProxy(routes, upstream.URL, verifyUsecase)
	if err != nil {
		t.Fatalf("NewMultiTargetProxy failed: %v", err)
	}

	adminKey := "test-admin-secret"
	cfg := &config.Config{
		AdminAPIKey: adminKey,
		Routes:      routes,
	}
	router := NewRouter(cfg, keyUsecase, verifyUsecase, repo, proxyHandler)

	// 1. Authorization なし / 不正キー -> 401
	t.Run("missing or invalid bearer returns 401", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/v1/keys/self/rotate", bytes.NewReader([]byte(`{}`)))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("missing auth expected 401, got %d", rec.Code)
		}

		reqBad := httptest.NewRequest(http.MethodPost, "/v1/keys/self/rotate", bytes.NewReader([]byte(`{}`)))
		reqBad.Header.Set("Authorization", "Bearer tlge-live-does-not-exist")
		reqBad.Header.Set("Content-Type", "application/json")
		recBad := httptest.NewRecorder()
		router.ServeHTTP(recBad, reqBad)
		if recBad.Code != http.StatusUnauthorized {
			t.Errorf("unknown key expected 401, got %d", recBad.Code)
		}
	})

	// 2. allow_self_rotate=false のキーを作成 -> 403 Forbidden
	createBody, _ := json.Marshal(entity.CreateKeyInput{
		Name:      "Service Client",
		ServiceID: "svc-caller",
		Scopes:    []string{"llm:*"},
	})
	reqCreate := httptest.NewRequest(http.MethodPost, "/v1/admin/keys", bytes.NewReader(createBody))
	reqCreate.Header.Set("Authorization", "Bearer "+adminKey)
	reqCreate.Header.Set("Content-Type", "application/json")
	recCreate := httptest.NewRecorder()
	router.ServeHTTP(recCreate, reqCreate)
	if recCreate.Code != http.StatusOK {
		t.Fatalf("CreateKey failed: %d %s", recCreate.Code, recCreate.Body.String())
	}

	var created entity.CreateKeyOutput
	if err := json.Unmarshal(recCreate.Body.Bytes(), &created); err != nil {
		t.Fatalf("unmarshal created key: %v", err)
	}

	reqForbidden := httptest.NewRequest(http.MethodPost, "/v1/keys/self/rotate", bytes.NewReader([]byte(`{}`)))
	reqForbidden.Header.Set("Authorization", "Bearer "+created.RawKey)
	reqForbidden.Header.Set("Content-Type", "application/json")
	recForbidden := httptest.NewRecorder()
	router.ServeHTTP(recForbidden, reqForbidden)
	if recForbidden.Code != http.StatusForbidden {
		t.Fatalf("expected 403 when allow_self_rotate is false, got %d: %s", recForbidden.Code, recForbidden.Body.String())
	}

	// 3. PATCH /v1/admin/keys/{key_id} で allow_self_rotate=true に更新
	allowTrue := true
	patchBody, _ := json.Marshal(entity.UpdateKeyInput{AllowSelfRotate: &allowTrue})
	reqPatch := httptest.NewRequest(http.MethodPatch, "/v1/admin/keys/"+created.KeyID, bytes.NewReader(patchBody))
	reqPatch.Header.Set("Authorization", "Bearer "+adminKey)
	reqPatch.Header.Set("Content-Type", "application/json")
	recPatch := httptest.NewRecorder()
	router.ServeHTTP(recPatch, reqPatch)
	if recPatch.Code != http.StatusOK {
		t.Fatalf("PATCH AllowSelfRotate failed: %d %s", recPatch.Code, recPatch.Body.String())
	}

	// 4. 猶予期間上限超過 -> 400 Bad Request
	reqBadGrace := httptest.NewRequest(http.MethodPost, "/v1/keys/self/rotate", bytes.NewReader([]byte(`{"grace_period_hours":200}`)))
	reqBadGrace.Header.Set("Authorization", "Bearer "+created.RawKey)
	reqBadGrace.Header.Set("Content-Type", "application/json")
	recBadGrace := httptest.NewRecorder()
	router.ServeHTTP(recBadGrace, reqBadGrace)
	if recBadGrace.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for grace_period_hours=200, got %d: %s", recBadGrace.Code, recBadGrace.Body.String())
	}

	// 5. ADMIN_API_KEY なしでセルフ・ローテーション成功 -> 200 OK
	reqRotate := httptest.NewRequest(http.MethodPost, "/v1/keys/self/rotate", bytes.NewReader([]byte(`{"grace_period_hours":12}`)))
	reqRotate.Header.Set("Authorization", "Bearer "+created.RawKey)
	reqRotate.Header.Set("Content-Type", "application/json")
	recRotate := httptest.NewRecorder()
	router.ServeHTTP(recRotate, reqRotate)
	if recRotate.Code != http.StatusOK {
		t.Fatalf("expected 200 OK on self rotate, got %d: %s", recRotate.Code, recRotate.Body.String())
	}

	var rotated entity.RotateKeyOutput
	if err := json.Unmarshal(recRotate.Body.Bytes(), &rotated); err != nil {
		t.Fatalf("unmarshal rotate output: %v", err)
	}
	if rotated.NewRawKey == "" || rotated.NewRawKey == created.RawKey {
		t.Fatalf("expected new raw key, got %q", rotated.NewRawKey)
	}
	if rotated.KeyID == "" || rotated.KeyID == created.KeyID {
		t.Fatalf("expected distinct new key_id on self rotate, got %q (old=%q)", rotated.KeyID, created.KeyID)
	}

	// 6. 旧キー (rotating) での再セルフ・ローテーション -> 409 Conflict
	reqOld := httptest.NewRequest(http.MethodPost, "/v1/keys/self/rotate", bytes.NewReader([]byte(`{}`)))
	reqOld.Header.Set("Authorization", "Bearer "+created.RawKey)
	reqOld.Header.Set("Content-Type", "application/json")
	recOld := httptest.NewRecorder()
	router.ServeHTTP(recOld, reqOld)
	if recOld.Code != http.StatusConflict {
		t.Errorf("expected 409 Conflict for rotating old key, got %d: %s", recOld.Code, recOld.Body.String())
	}

	// 7. 新キーは allow_self_rotate=true を引き継ぎ、再度セルフ・ローテーション可能 -> 200 OK
	reqSecond := httptest.NewRequest(http.MethodPost, "/v1/keys/self/rotate", bytes.NewReader([]byte(`{}`)))
	reqSecond.Header.Set("Authorization", "Bearer "+rotated.NewRawKey)
	reqSecond.Header.Set("Content-Type", "application/json")
	recSecond := httptest.NewRecorder()
	router.ServeHTTP(recSecond, reqSecond)
	if recSecond.Code != http.StatusOK {
		t.Errorf("expected 200 OK on second self rotate with new key, got %d: %s", recSecond.Code, recSecond.Body.String())
	}

	var rotatedSecond entity.RotateKeyOutput
	if err := json.Unmarshal(recSecond.Body.Bytes(), &rotatedSecond); err != nil {
		t.Fatalf("unmarshal second rotate output: %v", err)
	}
	if rotatedSecond.KeyID == "" || rotatedSecond.KeyID == rotated.KeyID {
		t.Fatalf("expected distinct new key_id on second self rotate, got %q", rotatedSecond.KeyID)
	}

	// 8. GET /v1/keys/self (401 / 200 & OldKeyHash マスク)
	reqSelfUnauth := httptest.NewRequest(http.MethodGet, "/v1/keys/self", nil)
	recSelfUnauth := httptest.NewRecorder()
	router.ServeHTTP(recSelfUnauth, reqSelfUnauth)
	if recSelfUnauth.Code != http.StatusUnauthorized {
		t.Errorf("GET /v1/keys/self without auth expected 401, got %d", recSelfUnauth.Code)
	}

	reqSelfNew := httptest.NewRequest(http.MethodGet, "/v1/keys/self", nil)
	reqSelfNew.Header.Set("Authorization", "Bearer "+rotatedSecond.NewRawKey)
	recSelfNew := httptest.NewRecorder()
	router.ServeHTTP(recSelfNew, reqSelfNew)
	if recSelfNew.Code != http.StatusOK {
		t.Fatalf("GET /v1/keys/self with new key expected 200, got %d: %s", recSelfNew.Code, recSelfNew.Body.String())
	}
	var selfNew entity.APIKey
	if err := json.Unmarshal(recSelfNew.Body.Bytes(), &selfNew); err != nil {
		t.Fatalf("unmarshal self key: %v", err)
	}
	if selfNew.KeyID != rotatedSecond.KeyID || selfNew.Status != entity.StatusActive || !selfNew.AllowSelfRotate {
		t.Errorf("unexpected self key metadata: %+v", selfNew)
	}

	// rotating 中の旧キー (rotated.NewRawKey) の GET /v1/keys/self では OldKeyHash が空にマスクされていること
	reqSelfOldRot := httptest.NewRequest(http.MethodGet, "/v1/keys/self", nil)
	reqSelfOldRot.Header.Set("Authorization", "Bearer "+rotated.NewRawKey)
	recSelfOldRot := httptest.NewRecorder()
	router.ServeHTTP(recSelfOldRot, reqSelfOldRot)
	if recSelfOldRot.Code != http.StatusOK {
		t.Fatalf("GET /v1/keys/self with rotating key expected 200, got %d: %s", recSelfOldRot.Code, recSelfOldRot.Body.String())
	}
	var selfOldRot entity.APIKey
	if err := json.Unmarshal(recSelfOldRot.Body.Bytes(), &selfOldRot); err != nil {
		t.Fatalf("unmarshal rotating self key: %v", err)
	}
	if selfOldRot.Rotation == nil || selfOldRot.Rotation.OldKeyHash != "" {
		t.Errorf("expected old_key_hash to be masked in GET /v1/keys/self, got %+v", selfOldRot.Rotation)
	}

	// 9. POST /v1/keys/self/revoke
	// 9.1 active キーは allow_self_rotate の有無に関わらず 403 Forbidden
	createRestrictedBody, _ := json.Marshal(entity.CreateKeyInput{
		Name:      "Restricted Key",
		ServiceID: "svc-restricted",
		Scopes:    []string{"llm:*"},
	})
	reqCreateRes := httptest.NewRequest(http.MethodPost, "/v1/admin/keys", bytes.NewReader(createRestrictedBody))
	reqCreateRes.Header.Set("Authorization", "Bearer "+adminKey)
	reqCreateRes.Header.Set("Content-Type", "application/json")
	recCreateRes := httptest.NewRecorder()
	router.ServeHTTP(recCreateRes, reqCreateRes)
	var createdRes entity.CreateKeyOutput
	if err := json.Unmarshal(recCreateRes.Body.Bytes(), &createdRes); err != nil {
		t.Fatalf("unmarshal restricted key: %v", err)
	}

	reqRevForbidden := httptest.NewRequest(http.MethodPost, "/v1/keys/self/revoke", nil)
	reqRevForbidden.Header.Set("Authorization", "Bearer "+createdRes.RawKey)
	recRevForbidden := httptest.NewRecorder()
	router.ServeHTTP(recRevForbidden, reqRevForbidden)
	if recRevForbidden.Code != http.StatusForbidden {
		t.Errorf("expected 403 Forbidden for restricted active self revoke, got %d: %s", recRevForbidden.Code, recRevForbidden.Body.String())
	}

	reqRevActiveAllowed := httptest.NewRequest(http.MethodPost, "/v1/keys/self/revoke", nil)
	reqRevActiveAllowed.Header.Set("Authorization", "Bearer "+rotatedSecond.NewRawKey)
	recRevActiveAllowed := httptest.NewRecorder()
	router.ServeHTTP(recRevActiveAllowed, reqRevActiveAllowed)
	if recRevActiveAllowed.Code != http.StatusForbidden {
		t.Errorf("expected 403 Forbidden for active key even with allow_self_rotate=true, got %d: %s", recRevActiveAllowed.Code, recRevActiveAllowed.Body.String())
	}

	// 9.2 rotating 中の旧キー (rotated.NewRawKey) を即時自己失効 -> 200 OK
	reqRevOld := httptest.NewRequest(http.MethodPost, "/v1/keys/self/revoke", nil)
	reqRevOld.Header.Set("Authorization", "Bearer "+rotated.NewRawKey)
	recRevOld := httptest.NewRecorder()
	router.ServeHTTP(recRevOld, reqRevOld)
	if recRevOld.Code != http.StatusOK {
		t.Fatalf("expected 200 OK on self revoke of rotating old key, got %d: %s", recRevOld.Code, recRevOld.Body.String())
	}

	// 旧キーは即時 401 になる一方、新キー (rotatedSecond.NewRawKey) は 200 のまま維持されること
	reqCheckOld := httptest.NewRequest(http.MethodGet, "/v1/keys/self", nil)
	reqCheckOld.Header.Set("Authorization", "Bearer "+rotated.NewRawKey)
	recCheckOld := httptest.NewRecorder()
	router.ServeHTTP(recCheckOld, reqCheckOld)
	if recCheckOld.Code != http.StatusUnauthorized {
		t.Errorf("expected 401 after self revoke for old key, got %d", recCheckOld.Code)
	}

	reqCheckNew := httptest.NewRequest(http.MethodGet, "/v1/keys/self", nil)
	reqCheckNew.Header.Set("Authorization", "Bearer "+rotatedSecond.NewRawKey)
	recCheckNew := httptest.NewRecorder()
	router.ServeHTTP(recCheckNew, reqCheckNew)
	if recCheckNew.Code != http.StatusOK {
		t.Errorf("expected new key to remain valid (200), got %d", recCheckNew.Code)
	}

	if upstreamCalled {
		t.Errorf("self-service key endpoints should not be forwarded to upstream proxy")
	}
}

func TestSelfRotateEndpoint_Expiration(t *testing.T) {
	repo := newFullMockKeyRepo()
	keyUsecase := usecase.NewKeyUsecase(repo, testHashSecret)
	limiter := ratelimit.NewInMemoryRateLimiter(time.Minute)
	defer limiter.Stop()
	verifyUsecase := usecase.NewVerifyUsecase(repo, limiter, testHashSecret)

	adminKey := "test-admin-secret"
	cfg := &config.Config{AdminAPIKey: adminKey}
	router := NewRouter(cfg, keyUsecase, verifyUsecase, repo, nil)

	// 1. 7日有効期限＋allow_self_rotate=true でキー発行
	createBody, _ := json.Marshal(entity.CreateKeyInput{
		Name:            "Expiring Key",
		ServiceID:       "svc-exp",
		Scopes:          []string{"llm:*"},
		ExpiresIn:       7 * 24 * 3600,
		AllowSelfRotate: true,
	})
	reqCreate := httptest.NewRequest(http.MethodPost, "/v1/admin/keys", bytes.NewReader(createBody))
	reqCreate.Header.Set("Authorization", "Bearer "+adminKey)
	reqCreate.Header.Set("Content-Type", "application/json")
	recCreate := httptest.NewRecorder()
	router.ServeHTTP(recCreate, reqCreate)
	if recCreate.Code != http.StatusOK {
		t.Fatalf("CreateKey failed: %d %s", recCreate.Code, recCreate.Body.String())
	}
	var created entity.CreateKeyOutput
	_ = json.Unmarshal(recCreate.Body.Bytes(), &created)

	// 2. PATCH で 30日に延長
	ttl30d := int64(30 * 24 * 3600)
	patchBody, _ := json.Marshal(entity.UpdateKeyInput{ExpiresIn: &ttl30d})
	reqPatch := httptest.NewRequest(http.MethodPatch, "/v1/admin/keys/"+created.KeyID, bytes.NewReader(patchBody))
	reqPatch.Header.Set("Authorization", "Bearer "+adminKey)
	reqPatch.Header.Set("Content-Type", "application/json")
	recPatch := httptest.NewRecorder()
	router.ServeHTTP(recPatch, reqPatch)
	if recPatch.Code != http.StatusOK {
		t.Fatalf("PATCH expires_in failed: %d %s", recPatch.Code, recPatch.Body.String())
	}
	var patched entity.APIKey
	_ = json.Unmarshal(recPatch.Body.Bytes(), &patched)
	if patched.ExpiresAt == nil || *patched.ExpiresAt < time.Now().UTC().Add(29*24*time.Hour).Unix() {
		t.Fatalf("expected ~30d ExpiresAt after PATCH, got %v", patched.ExpiresAt)
	}

	// 3. POST /v1/keys/self/rotate で元の TTL 超過指定 -> 400 Bad Request
	reqExtend := httptest.NewRequest(http.MethodPost, "/v1/keys/self/rotate", bytes.NewReader([]byte(`{"expires_in":7776000}`)))
	reqExtend.Header.Set("Authorization", "Bearer "+created.RawKey)
	reqExtend.Header.Set("Content-Type", "application/json")
	recExtend := httptest.NewRecorder()
	router.ServeHTTP(recExtend, reqExtend)
	if recExtend.Code != http.StatusBadRequest {
		t.Errorf("expected 400 Bad Request when self-rotate exceeds TTL, got %d: %s", recExtend.Code, recExtend.Body.String())
	}

	// 4. POST /v1/keys/self/rotate (expires_in 未指定) -> 200 OK & expires_at リフレッシュ
	reqSelfRot := httptest.NewRequest(http.MethodPost, "/v1/keys/self/rotate", bytes.NewReader([]byte(`{}`)))
	reqSelfRot.Header.Set("Authorization", "Bearer "+created.RawKey)
	reqSelfRot.Header.Set("Content-Type", "application/json")
	recSelfRot := httptest.NewRecorder()
	router.ServeHTTP(recSelfRot, reqSelfRot)
	if recSelfRot.Code != http.StatusOK {
		t.Fatalf("expected 200 OK on self rotate refresh, got %d: %s", recSelfRot.Code, recSelfRot.Body.String())
	}
	var rotOut entity.RotateKeyOutput
	_ = json.Unmarshal(recSelfRot.Body.Bytes(), &rotOut)
	if rotOut.ExpiresAt == nil || *rotOut.ExpiresAt < time.Now().UTC().Add(29*24*time.Hour).Unix() {
		t.Errorf("expected refreshed ExpiresAt ~30d in RotateKeyOutput, got %v", rotOut.ExpiresAt)
	}

	// 5. PATCH で expires_in: 0 (無期限化)
	zero := int64(0)
	patchClearBody, _ := json.Marshal(entity.UpdateKeyInput{ExpiresIn: &zero})
	reqClear := httptest.NewRequest(http.MethodPatch, "/v1/admin/keys/"+rotOut.KeyID, bytes.NewReader(patchClearBody))
	reqClear.Header.Set("Authorization", "Bearer "+adminKey)
	reqClear.Header.Set("Content-Type", "application/json")
	recClear := httptest.NewRecorder()
	router.ServeHTTP(recClear, reqClear)
	if recClear.Code != http.StatusOK {
		t.Fatalf("PATCH expires_in=0 failed: %d %s", recClear.Code, recClear.Body.String())
	}
	var cleared entity.APIKey
	_ = json.Unmarshal(recClear.Body.Bytes(), &cleared)
	if cleared.ExpiresAt != nil {
		t.Errorf("expected nil ExpiresAt after clearing, got %v", *cleared.ExpiresAt)
	}
}
