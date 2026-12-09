package usecase

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/kanmon-hq/tollgate/internal/domain/entity"
)

const testHashSecret = "test-api-key-hash-secret"

func mustHashKey(t *testing.T, rawKey string) string {
	t.Helper()
	hash, err := HashKey(rawKey, testHashSecret)
	if err != nil {
		t.Fatalf("HashKey failed: %v", err)
	}
	return hash
}

func TestKeyUsecase_CRUD_and_Lifecycle(t *testing.T) {
	ctx := context.Background()

	keysByHash := make(map[string]*entity.APIKey)
	keysByID := make(map[string]*entity.APIKey)

	mockRepo := &MockKeyRepository{
		PutKeyFunc: func(ctx context.Context, key *entity.APIKey) error {
			keysByHash[key.GetHash()] = key
			keysByID[key.KeyID] = key
			return nil
		},
		GetKeyByIDFunc: func(ctx context.Context, keyID string) (*entity.APIKey, error) {
			return keysByID[keyID], nil
		},
		ListKeysByTenantFunc: func(ctx context.Context, tenantID string) ([]*entity.APIKey, error) {
			var list []*entity.APIKey
			for _, k := range keysByHash {
				if k.TenantID == tenantID {
					list = append(list, k)
				}
			}
			return list, nil
		},
		UpdateKeySettingsFunc: func(ctx context.Context, keyHash string, input entity.UpdateKeyInput) (*entity.APIKey, error) {
			k := keysByHash[keyHash]
			if k != nil && input.Name != nil {
				k.Name = *input.Name
			}
			if k != nil && input.RateLimitRPM != nil {
				k.RateLimitRPM = *input.RateLimitRPM
			}
			return k, nil
		},
		UpdateKeyStatusFunc: func(ctx context.Context, keyHash string, status entity.KeyStatus, isActive bool) error {
			k := keysByHash[keyHash]
			if k != nil {
				k.Status = status
				k.IsActive = isActive
			}
			return nil
		},
		RotateKeyFunc: func(ctx context.Context, params entity.RotateKeyParams) (*entity.APIKey, error) {
			oldK := keysByHash[params.OldKeyHash]
			if oldK == nil {
				return nil, errors.New("old key not found")
			}
			oldK.Status = entity.StatusRotating
			newK := *oldK
			newK.PK = "KEY#" + params.NewKeyHash
			if params.NewKeyID != "" {
				newK.KeyID = params.NewKeyID
			}
			newK.KeyPrefix = params.NewKeyPrefix
			newK.Status = entity.StatusActive
			newK.IsActive = true
			keysByHash[params.NewKeyHash] = &newK
			keysByID[newK.KeyID] = &newK
			return &newK, nil
		},
		DeleteKeyFunc: func(ctx context.Context, keyHash string) error {
			if k := keysByHash[keyHash]; k != nil {
				delete(keysByID, k.KeyID)
				delete(keysByHash, keyHash)
			}
			return nil
		},
	}
	usecase := NewKeyUsecase(mockRepo, testHashSecret)

	// 1. CreateKey (Success)
	createOut, err := usecase.CreateKey(ctx, entity.CreateKeyInput{
		Name:         "Service Alpha",
		TenantID:     "tenant-100",
		ServiceID:    "svc-alpha",
		Scopes:       []string{"users:read", "users:write"},
		RateLimitRPM: 120,
		MonthlyQuota: 5000,
		ExpiresIn:    3600,
	})
	if err != nil {
		t.Fatalf("CreateKey failed: %v", err)
	}
	if createOut.RawKey == "" || createOut.KeyID == "" || createOut.RateLimitRPM != 120 {
		t.Fatalf("unexpected create output: %+v", createOut)
	}
	if createOut.ExpiresAt == nil {
		t.Fatalf("expected ExpiresAt to be set")
	}

	keyID := createOut.KeyID

	// 2. GetKey (Success)
	gotKey, err := usecase.GetKey(ctx, keyID)
	if err != nil {
		t.Fatalf("GetKey failed: %v", err)
	}
	if gotKey.Name != "Service Alpha" || gotKey.TenantID != "tenant-100" {
		t.Fatalf("unexpected key returned: %+v", gotKey)
	}

	// 3. ListKeys
	listKeys, err := usecase.ListKeys(ctx, "tenant-100")
	if err != nil {
		t.Fatalf("ListKeys failed: %v", err)
	}
	if len(listKeys) != 1 || listKeys[0].KeyID != keyID {
		t.Fatalf("unexpected list keys: %+v", listKeys)
	}

	// 4. UpdateKey
	newName := "Updated Service Alpha"
	newRPM := 300
	newScopes := []string{"admin:*"}
	newQuota := int64(10000)
	updatedKey, err := usecase.UpdateKey(ctx, keyID, entity.UpdateKeyInput{
		Name:         &newName,
		RateLimitRPM: &newRPM,
		Scopes:       &newScopes,
		MonthlyQuota: &newQuota,
	})
	if err != nil {
		t.Fatalf("UpdateKey failed: %v", err)
	}
	if updatedKey.Name != newName || updatedKey.RateLimitRPM != 300 {
		t.Fatalf("unexpected updated key: %+v", updatedKey)
	}

	// 5. SuspendKey
	suspended, err := usecase.SuspendKey(ctx, keyID)
	if err != nil {
		t.Fatalf("SuspendKey failed: %v", err)
	}
	if suspended.Status != entity.StatusSuspended || suspended.IsActive {
		t.Fatalf("key not suspended: %+v", suspended)
	}

	// 6. ResumeKey
	resumed, err := usecase.ResumeKey(ctx, keyID)
	if err != nil {
		t.Fatalf("ResumeKey failed: %v", err)
	}
	if resumed.Status != entity.StatusActive || !resumed.IsActive {
		t.Fatalf("key not resumed: %+v", resumed)
	}

	// 7. RotateKey
	rotateOut, err := usecase.RotateKey(ctx, keyID, entity.RotateKeyInput{
		GracePeriodHours: 48,
	})
	if err != nil {
		t.Fatalf("RotateKey failed: %v", err)
	}
	if rotateOut.NewRawKey == "" || rotateOut.KeyPrefix == "" || rotateOut.KeyID == "" || rotateOut.KeyID == keyID {
		t.Fatalf("unexpected rotate output (expected distinct new key_id): %+v", rotateOut)
	}

	// 8. DeleteKey (旧キーを削除しても新キーは active のまま残る)
	if err := usecase.DeleteKey(ctx, keyID); err != nil {
		t.Fatalf("DeleteKey failed: %v", err)
	}

	// 9. GetKey (旧キー Not Found、新キー Active)
	_, err = usecase.GetKey(ctx, keyID)
	if err == nil {
		t.Fatalf("expected error for deleted key")
	}
	newGotKey, err := usecase.GetKey(ctx, rotateOut.KeyID)
	if err != nil || newGotKey == nil || newGotKey.Status != entity.StatusActive {
		t.Fatalf("expected rotated new key to remain active, got %+v, err=%v", newGotKey, err)
	}
}

func TestKeyUsecase_ValidationAndErrors(t *testing.T) {
	ctx := context.Background()
	mockRepo := &MockKeyRepository{}
	usecase := NewKeyUsecase(mockRepo, testHashSecret)

	t.Run("CreateKey missing service_id", func(t *testing.T) {
		_, err := usecase.CreateKey(ctx, entity.CreateKeyInput{
			Name:      "Invalid Key",
			ServiceID: "",
		})
		if err == nil {
			t.Fatalf("expected validation error")
		}
	})

	t.Run("CreateKey with repo failure", func(t *testing.T) {
		errRepo := &MockKeyRepository{
			PutKeyFunc: func(ctx context.Context, key *entity.APIKey) error {
				return errors.New("db error")
			},
		}
		errUsecase := NewKeyUsecase(errRepo, testHashSecret)
		_, err := errUsecase.CreateKey(ctx, entity.CreateKeyInput{
			Name:      "Test",
			ServiceID: "svc",
		})
		if err == nil {
			t.Fatalf("expected error on repo PutKey failure")
		}
	})

	t.Run("GetKey with repo error", func(t *testing.T) {
		errRepo := &MockKeyRepository{
			GetKeyByIDFunc: func(ctx context.Context, keyID string) (*entity.APIKey, error) {
				return nil, errors.New("db find error")
			},
		}
		errUsecase := NewKeyUsecase(errRepo, testHashSecret)
		_, err := errUsecase.GetKey(ctx, "nonexistent")
		if err == nil {
			t.Fatalf("expected db error")
		}
	})

	t.Run("SuspendKey on non-existent key", func(t *testing.T) {
		_, err := usecase.SuspendKey(ctx, "invalid-key-id")
		if err == nil {
			t.Fatalf("expected not found error")
		}
	})

	t.Run("ResumeKey on non-existent key", func(t *testing.T) {
		_, err := usecase.ResumeKey(ctx, "invalid-key-id")
		if err == nil {
			t.Fatalf("expected not found error")
		}
	})

	t.Run("RotateKey on non-existent key", func(t *testing.T) {
		_, err := usecase.RotateKey(ctx, "invalid-key-id", entity.RotateKeyInput{})
		if err == nil {
			t.Fatalf("expected not found error")
		}
	})

	t.Run("DeleteKey on non-existent key", func(t *testing.T) {
		err := usecase.DeleteKey(ctx, "invalid-key-id")
		if err == nil {
			t.Fatalf("expected not found error")
		}
	})
}

func TestKeyUsecase_RevokeTenantKeys(t *testing.T) {
	ctx := context.Background()

	t.Run("Empty tenantID validation error", func(t *testing.T) {
		u := NewKeyUsecase(&MockKeyRepository{}, testHashSecret)
		_, err := u.RevokeTenantKeys(ctx, "")
		if err == nil {
			t.Fatalf("expected validation error for empty tenant_id")
		}
	})

	t.Run("Revoke tenant keys success and idempotency", func(t *testing.T) {
		revokedCount := 3
		callCount := 0
		mockRepo := &MockKeyRepository{
			RevokeKeysByTenantIDFunc: func(ctx context.Context, tenantID string) (int, error) {
				callCount++
				if tenantID != "tenant-target" {
					return 0, nil
				}
				if callCount == 1 {
					return revokedCount, nil
				}
				// 2回目の実行では既に失効済みのため 0 件
				return 0, nil
			},
		}

		u := NewKeyUsecase(mockRepo, testHashSecret)

		// 1回目実行
		out1, err := u.RevokeTenantKeys(ctx, "tenant-target")
		if err != nil {
			t.Fatalf("RevokeTenantKeys failed: %v", err)
		}
		if out1.TenantID != "tenant-target" || out1.RevokedCount != 3 {
			t.Fatalf("unexpected out1: %+v", out1)
		}

		// 2回目実行（冪等性確認）
		out2, err := u.RevokeTenantKeys(ctx, "tenant-target")
		if err != nil {
			t.Fatalf("RevokeTenantKeys (idempotent call) failed: %v", err)
		}
		if out2.TenantID != "tenant-target" || out2.RevokedCount != 0 {
			t.Fatalf("unexpected out2: %+v", out2)
		}
	})

	t.Run("Repo error propagation", func(t *testing.T) {
		mockRepo := &MockKeyRepository{
			RevokeKeysByTenantIDFunc: func(ctx context.Context, tenantID string) (int, error) {
				return 0, errors.New("database connection failed")
			},
		}

		u := NewKeyUsecase(mockRepo, testHashSecret)
		_, err := u.RevokeTenantKeys(ctx, "tenant-error")
		if err == nil {
			t.Fatalf("expected error from repository")
		}
	})
}

func TestHashKey_RequiresSecret(t *testing.T) {
	if _, err := HashKey("tlge-live-sample", ""); err == nil {
		t.Fatalf("expected error when secret is empty")
	}
	if _, err := HashKey("tlge-live-sample", "   "); err == nil {
		t.Fatalf("expected error when secret is whitespace")
	}

	hash, err := HashKey("tlge-live-sample", testHashSecret)
	if err != nil {
		t.Fatalf("unexpected error with valid secret: %v", err)
	}
	if hash == "" {
		t.Fatalf("expected non-empty hash")
	}
}

func TestKeyUsecase_EmptyHashSecretErrors(t *testing.T) {
	ctx := context.Background()
	repo := &MockKeyRepository{
		GetKeyByIDFunc: func(ctx context.Context, keyID string) (*entity.APIKey, error) {
			return &entity.APIKey{
				PK:        "KEY#old",
				KeyID:     keyID,
				ServiceID: "svc",
				Status:    entity.StatusActive,
				IsActive:  true,
			}, nil
		},
	}
	uc := NewKeyUsecase(repo, "")

	t.Run("CreateKey fails without hash secret", func(t *testing.T) {
		_, err := uc.CreateKey(ctx, entity.CreateKeyInput{
			Name:      "No Secret",
			ServiceID: "svc",
		})
		if err == nil {
			t.Fatalf("expected error when hashSecret is empty")
		}
	})

	t.Run("RotateKey fails without hash secret", func(t *testing.T) {
		_, err := uc.RotateKey(ctx, "kid-1", entity.RotateKeyInput{GracePeriodHours: 1})
		if err == nil {
			t.Fatalf("expected error when hashSecret is empty")
		}
	})
}

func TestKeyUsecase_SelfRotateKey(t *testing.T) {
	ctx := context.Background()

	keysByHash := make(map[string]*entity.APIKey)
	repo := &MockKeyRepository{
		PutKeyFunc: func(ctx context.Context, key *entity.APIKey) error {
			keysByHash[key.GetHash()] = key
			return nil
		},
		GetKeyByHashFunc: func(ctx context.Context, keyHash string) (*entity.APIKey, error) {
			return keysByHash[keyHash], nil
		},
		RotateKeyFunc: func(ctx context.Context, params entity.RotateKeyParams) (*entity.APIKey, error) {
			oldK := keysByHash[params.OldKeyHash]
			if oldK == nil {
				return nil, errors.New("old key not found")
			}
			oldK.Status = entity.StatusRotating
			newK := *oldK
			newK.PK = "KEY#" + params.NewKeyHash
			if params.NewKeyID != "" {
				newK.KeyID = params.NewKeyID
			}
			newK.KeyPrefix = params.NewKeyPrefix
			newK.Status = entity.StatusActive
			newK.IsActive = true
			keysByHash[params.NewKeyHash] = &newK
			return &newK, nil
		},
	}
	uc := NewKeyUsecase(repo, testHashSecret)

	// 1. allow_self_rotate: true で作成 -> デフォルト 24h & カスタム猶予期間成功
	createdAllowed, err := uc.CreateKey(ctx, entity.CreateKeyInput{
		Name:            "Self Rotate Enabled",
		ServiceID:       "svc-self",
		Scopes:          []string{"llm:*"},
		AllowSelfRotate: true,
	})
	if err != nil {
		t.Fatalf("CreateKey failed: %v", err)
	}

	rotOut, err := uc.SelfRotateKey(ctx, createdAllowed.RawKey, entity.SelfRotateKeyInput{})
	if err != nil {
		t.Fatalf("SelfRotateKey default grace failed: %v", err)
	}
	if rotOut.NewRawKey == "" || rotOut.NewRawKey == createdAllowed.RawKey {
		t.Fatalf("expected distinct new raw key, got %q", rotOut.NewRawKey)
	}
	if time.Until(rotOut.GracePeriodExpiresAt) < 23*time.Hour {
		t.Errorf("expected ~24h default grace period, got %v", rotOut.GracePeriodExpiresAt)
	}

	// 旧キー (rotating) での連鎖ローテーションは ErrKeyNotActiveForRotation
	if _, err := uc.SelfRotateKey(ctx, createdAllowed.RawKey, entity.SelfRotateKeyInput{}); !errors.Is(err, entity.ErrKeyNotActiveForRotation) {
		t.Errorf("expected ErrKeyNotActiveForRotation for rotating key, got %v", err)
	}

	// 新キーは allow_self_rotate=true を引き継ぎ、カスタム猶予期間 (48h) で再ローテーション可能
	rotOut2, err := uc.SelfRotateKey(ctx, rotOut.NewRawKey, entity.SelfRotateKeyInput{GracePeriodHours: 48})
	if err != nil {
		t.Fatalf("SelfRotateKey with new key failed: %v", err)
	}
	if time.Until(rotOut2.GracePeriodExpiresAt) < 47*time.Hour {
		t.Errorf("expected ~48h custom grace period, got %v", rotOut2.GracePeriodExpiresAt)
	}

	// 2. allow_self_rotate: false は拒否
	createdDisallowed, err := uc.CreateKey(ctx, entity.CreateKeyInput{
		Name:      "Self Rotate Disabled",
		ServiceID: "svc-no-self",
		Scopes:    []string{"llm:*"},
	})
	if err != nil {
		t.Fatalf("CreateKey failed: %v", err)
	}
	if _, err := uc.SelfRotateKey(ctx, createdDisallowed.RawKey, entity.SelfRotateKeyInput{}); !errors.Is(err, entity.ErrSelfRotateNotAllowed) {
		t.Errorf("expected ErrSelfRotateNotAllowed, got %v", err)
	}

	// 3. suspended / revoked / expired / 不明キーの拒否
	for _, tc := range []struct {
		name string
		raw  string
		mod  func(k *entity.APIKey)
	}{
		{
			name: "suspended",
			raw:  "tlge-live-suspended-self-rot",
			mod: func(k *entity.APIKey) {
				k.Status = entity.StatusSuspended
				k.IsActive = false
			},
		},
		{
			name: "revoked",
			raw:  "tlge-live-revoked-self-rot",
			mod: func(k *entity.APIKey) {
				k.Status = entity.StatusRevoked
				k.IsActive = false
			},
		},
		{
			name: "expired",
			raw:  "tlge-live-expired-self-rot",
			mod: func(k *entity.APIKey) {
				past := time.Now().Add(-time.Hour).Unix()
				k.ExpiresAt = &past
			},
		},
	} {
		hash := mustHashKey(t, tc.raw)
		k := &entity.APIKey{
			PK:              "KEY#" + hash,
			KeyID:           "kid-" + tc.name,
			ServiceID:       "svc",
			Status:          entity.StatusActive,
			IsActive:        true,
			AllowSelfRotate: true,
		}
		tc.mod(k)
		keysByHash[hash] = k

		if _, err := uc.SelfRotateKey(ctx, tc.raw, entity.SelfRotateKeyInput{}); !errors.Is(err, entity.ErrInvalidAPIKey) {
			t.Errorf("%s: expected ErrInvalidAPIKey, got %v", tc.name, err)
		}
	}

	if _, err := uc.SelfRotateKey(ctx, "tlge-live-unknown", entity.SelfRotateKeyInput{}); !errors.Is(err, entity.ErrInvalidAPIKey) {
		t.Errorf("unknown key: expected ErrInvalidAPIKey, got %v", err)
	}

	// 4. 猶予期間範囲外 (-1, 169)
	for _, hours := range []int{-1, 169} {
		if _, err := uc.SelfRotateKey(ctx, rotOut2.NewRawKey, entity.SelfRotateKeyInput{GracePeriodHours: hours}); !errors.Is(err, entity.ErrInvalidGracePeriod) {
			t.Errorf("grace_period_hours=%d: expected ErrInvalidGracePeriod, got %v", hours, err)
		}
	}
}

func TestKeyUsecase_GetSelfKey(t *testing.T) {
	ctx := context.Background()
	keysByHash := make(map[string]*entity.APIKey)
	repo := &MockKeyRepository{
		GetKeyByHashFunc: func(ctx context.Context, keyHash string) (*entity.APIKey, error) {
			return keysByHash[keyHash], nil
		},
	}
	uc := NewKeyUsecase(repo, testHashSecret)

	// 1. active キー取得成功
	rawActive := "tlge-live-selfget-active"
	hashActive := mustHashKey(t, rawActive)
	keysByHash[hashActive] = &entity.APIKey{
		PK:              "KEY#" + hashActive,
		KeyID:           "kid-active",
		KeyPrefix:       "tlge-live-self",
		ServiceID:       "svc-get",
		Status:          entity.StatusActive,
		IsActive:        true,
		AllowSelfRotate: true,
	}
	gotActive, err := uc.GetSelfKey(ctx, rawActive)
	if err != nil {
		t.Fatalf("GetSelfKey active failed: %v", err)
	}
	if gotActive.KeyID != "kid-active" || !gotActive.AllowSelfRotate {
		t.Errorf("unexpected active self key: %+v", gotActive)
	}

	// 2. 猶予期間内 rotating キー取得成功 & OldKeyHash マスク確認
	rawRotValid := "tlge-live-selfget-rot-valid"
	hashRotValid := mustHashKey(t, rawRotValid)
	keysByHash[hashRotValid] = &entity.APIKey{
		PK:        "KEY#" + hashRotValid,
		KeyID:     "kid-rot-valid",
		ServiceID: "svc-get",
		Status:    entity.StatusRotating,
		IsActive:  true,
		Rotation: &entity.RotationMeta{
			OldKeyHash:           hashRotValid,
			GracePeriodExpiresAt: time.Now().Add(time.Hour),
		},
	}
	gotRot, err := uc.GetSelfKey(ctx, rawRotValid)
	if err != nil {
		t.Fatalf("GetSelfKey rotating valid failed: %v", err)
	}
	if gotRot.Rotation == nil || gotRot.Rotation.OldKeyHash != "" {
		t.Errorf("expected Rotation.OldKeyHash to be masked, got %+v", gotRot.Rotation)
	}
	if keysByHash[hashRotValid].Rotation.OldKeyHash != hashRotValid {
		t.Errorf("expected stored key Rotation.OldKeyHash to remain unchanged")
	}

	// 3. 無効ケース (猶予期限切れ rotating / suspended / revoked / expired / 不明)
	rawRotExpired := "tlge-live-selfget-rot-expired"
	hashRotExpired := mustHashKey(t, rawRotExpired)
	keysByHash[hashRotExpired] = &entity.APIKey{
		PK:       "KEY#" + hashRotExpired,
		KeyID:    "kid-rot-exp",
		Status:   entity.StatusRotating,
		IsActive: true,
		Rotation: &entity.RotationMeta{
			OldKeyHash:           hashRotExpired,
			GracePeriodExpiresAt: time.Now().Add(-time.Minute),
		},
	}

	rawSusp := "tlge-live-selfget-susp"
	hashSusp := mustHashKey(t, rawSusp)
	keysByHash[hashSusp] = &entity.APIKey{PK: "KEY#" + hashSusp, KeyID: "kid-susp", Status: entity.StatusSuspended, IsActive: false}

	rawRev := "tlge-live-selfget-rev"
	hashRev := mustHashKey(t, rawRev)
	keysByHash[hashRev] = &entity.APIKey{PK: "KEY#" + hashRev, KeyID: "kid-rev", Status: entity.StatusRevoked, IsActive: false}

	rawExp := "tlge-live-selfget-exp"
	hashExp := mustHashKey(t, rawExp)
	past := time.Now().Add(-time.Hour).Unix()
	keysByHash[hashExp] = &entity.APIKey{PK: "KEY#" + hashExp, KeyID: "kid-exp", Status: entity.StatusActive, IsActive: true, ExpiresAt: &past}

	for _, raw := range []string{rawRotExpired, rawSusp, rawRev, rawExp, "tlge-live-unknown", ""} {
		if _, err := uc.GetSelfKey(ctx, raw); !errors.Is(err, entity.ErrInvalidAPIKey) {
			t.Errorf("raw=%q expected ErrInvalidAPIKey, got %v", raw, err)
		}
	}
}

func TestKeyUsecase_SelfRevokeKey(t *testing.T) {
	ctx := context.Background()
	keysByHash := make(map[string]*entity.APIKey)
	repo := &MockKeyRepository{
		GetKeyByHashFunc: func(ctx context.Context, keyHash string) (*entity.APIKey, error) {
			return keysByHash[keyHash], nil
		},
		UpdateKeyStatusFunc: func(ctx context.Context, keyHash string, status entity.KeyStatus, isActive bool) error {
			if k, ok := keysByHash[keyHash]; ok {
				k.Status = status
				k.IsActive = isActive
			}
			return nil
		},
	}
	uc := NewKeyUsecase(repo, testHashSecret)

	// 1. active キーは allow_self_rotate の有無に関わらず ErrSelfRevokeNotAllowed
	for _, tc := range []struct {
		name            string
		raw             string
		allowSelfRotate bool
	}{
		{name: "active with allow_self_rotate=true", raw: "tlge-live-selfrev-active-allowed", allowSelfRotate: true},
		{name: "active with allow_self_rotate=false", raw: "tlge-live-selfrev-active-disallowed", allowSelfRotate: false},
	} {
		hash := mustHashKey(t, tc.raw)
		keysByHash[hash] = &entity.APIKey{
			PK:              "KEY#" + hash,
			KeyID:           "kid-" + tc.name,
			KeyPrefix:       "tlge-live-self",
			Status:          entity.StatusActive,
			IsActive:        true,
			AllowSelfRotate: tc.allowSelfRotate,
		}
		if _, err := uc.SelfRevokeKey(ctx, tc.raw); !errors.Is(err, entity.ErrSelfRevokeNotAllowed) {
			t.Errorf("%s: expected ErrSelfRevokeNotAllowed, got %v", tc.name, err)
		}
	}

	// 2. rotating 中の旧キーは自己失効可能、失効後は GetSelfKey も拒否される
	rawRotating := "tlge-live-selfrev-rotating"
	hashRotating := mustHashKey(t, rawRotating)
	keysByHash[hashRotating] = &entity.APIKey{
		PK:              "KEY#" + hashRotating,
		KeyID:           "kid-rev-rot",
		KeyPrefix:       "tlge-live-self",
		Status:          entity.StatusRotating,
		IsActive:        true,
		AllowSelfRotate: false,
		Rotation: &entity.RotationMeta{
			OldKeyHash:           hashRotating,
			GracePeriodExpiresAt: time.Now().Add(time.Hour),
		},
	}
	revOut, err := uc.SelfRevokeKey(ctx, rawRotating)
	if err != nil {
		t.Fatalf("SelfRevokeKey rotating old key failed: %v", err)
	}
	if revOut.Status != string(entity.StatusRevoked) || revOut.KeyID != "kid-rev-rot" {
		t.Errorf("unexpected SelfRevokeKey output: %+v", revOut)
	}
	if _, err := uc.GetSelfKey(ctx, rawRotating); !errors.Is(err, entity.ErrInvalidAPIKey) {
		t.Errorf("expected GetSelfKey to fail after self-revoke, got %v", err)
	}
}

func TestKeyUsecase_ExpirationRefreshAndUpdate(t *testing.T) {
	ctx := context.Background()
	keysByHash := make(map[string]*entity.APIKey)
	keysByID := make(map[string]*entity.APIKey)

	repo := &MockKeyRepository{
		PutKeyFunc: func(ctx context.Context, key *entity.APIKey) error {
			keysByHash[key.GetHash()] = key
			keysByID[key.KeyID] = key
			return nil
		},
		GetKeyByHashFunc: func(ctx context.Context, keyHash string) (*entity.APIKey, error) {
			return keysByHash[keyHash], nil
		},
		GetKeyByIDFunc: func(ctx context.Context, keyID string) (*entity.APIKey, error) {
			return keysByID[keyID], nil
		},
		UpdateKeySettingsFunc: func(ctx context.Context, keyHash string, input entity.UpdateKeyInput) (*entity.APIKey, error) {
			k := keysByHash[keyHash]
			if k == nil {
				return nil, nil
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
				k.TTLSeconds = max(int64(0), *input.TTLSeconds)
			}
			return k, nil
		},
		RotateKeyFunc: func(ctx context.Context, params entity.RotateKeyParams) (*entity.APIKey, error) {
			oldK := keysByHash[params.OldKeyHash]
			if oldK == nil {
				return nil, errors.New("old key not found")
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
			keysByHash[params.NewKeyHash] = &newK
			keysByID[newK.KeyID] = &newK
			return &newK, nil
		},
	}
	uc := NewKeyUsecase(repo, testHashSecret)

	// 1. 30日 TTL キーを作成し、残5日状態をシミュレート
	ttl30d := int64(30 * 24 * 3600)
	created, err := uc.CreateKey(ctx, entity.CreateKeyInput{
		Name:            "TTL Key",
		ServiceID:       "svc-ttl",
		Scopes:          []string{"llm:*"},
		ExpiresIn:       ttl30d,
		AllowSelfRotate: true,
	})
	if err != nil {
		t.Fatalf("CreateKey failed: %v", err)
	}
	almostExpired := time.Now().UTC().Add(5 * 24 * time.Hour).Unix()
	stored := keysByID[created.KeyID]
	stored.ExpiresAt = &almostExpired

	// 2. SelfRotateKey (expires_in 未指定) -> 現在時刻 + 30日へ自動リフレッシュ
	rot1, err := uc.SelfRotateKey(ctx, created.RawKey, entity.SelfRotateKeyInput{})
	if err != nil {
		t.Fatalf("SelfRotateKey refresh failed: %v", err)
	}
	if rot1.ExpiresAt == nil || *rot1.ExpiresAt < time.Now().UTC().Add(29*24*time.Hour).Unix() {
		t.Fatalf("expected refreshed ExpiresAt ~30d from now, got %v", rot1.ExpiresAt)
	}

	// 3. SelfRotateKey で元の TTL を超える延長や 0 (無期限化) は拒否
	tooLong := ttl30d + 3600
	if _, err := uc.SelfRotateKey(ctx, rot1.NewRawKey, entity.SelfRotateKeyInput{ExpiresIn: &tooLong}); !errors.Is(err, entity.ErrInvalidExpiresIn) {
		t.Errorf("expected ErrInvalidExpiresIn when extending TTL via self-rotate, got %v", err)
	}
	zero := int64(0)
	if _, err := uc.SelfRotateKey(ctx, rot1.NewRawKey, entity.SelfRotateKeyInput{ExpiresIn: &zero}); !errors.Is(err, entity.ErrInvalidExpiresIn) {
		t.Errorf("expected ErrInvalidExpiresIn when clearing expiry via self-rotate, got %v", err)
	}

	// 4. SelfRotateKey で短縮 (7日) は成功し、さらに次のローテーションでは短縮後の TTL 7日を引き継ぐ
	ttl7d := int64(7 * 24 * 3600)
	rot2, err := uc.SelfRotateKey(ctx, rot1.NewRawKey, entity.SelfRotateKeyInput{ExpiresIn: &ttl7d})
	if err != nil {
		t.Fatalf("SelfRotateKey shorten failed: %v", err)
	}
	if rot2.ExpiresAt == nil || *rot2.ExpiresAt > time.Now().UTC().Add(8*24*time.Hour).Unix() {
		t.Fatalf("expected ~7d ExpiresAt, got %v", rot2.ExpiresAt)
	}
	ttl14d := int64(14 * 24 * 3600)
	if _, err := uc.SelfRotateKey(ctx, rot2.NewRawKey, entity.SelfRotateKeyInput{ExpiresIn: &ttl14d}); !errors.Is(err, entity.ErrInvalidExpiresIn) {
		t.Errorf("expected ErrInvalidExpiresIn exceeding new 7d TTL, got %v", err)
	}

	// 5. 管理者 RotateKey では延長 (60日) および 0 (無期限化) が可能 (rotating 中の旧キーは拒否)
	if _, err := uc.RotateKey(ctx, created.KeyID, entity.RotateKeyInput{}); !errors.Is(err, entity.ErrKeyNotActiveForRotation) {
		t.Errorf("expected ErrKeyNotActiveForRotation for rotating key, got %v", err)
	}
	ttl60d := int64(60 * 24 * 3600)
	rotAdminExt, err := uc.RotateKey(ctx, rot2.KeyID, entity.RotateKeyInput{ExpiresIn: &ttl60d})
	if err != nil {
		t.Fatalf("admin RotateKey extend failed: %v", err)
	}
	if rotAdminExt.ExpiresAt == nil || *rotAdminExt.ExpiresAt < time.Now().UTC().Add(59*24*time.Hour).Unix() {
		t.Errorf("expected ~60d ExpiresAt after admin rotate, got %v", rotAdminExt.ExpiresAt)
	}
	rotAdminNoExp, err := uc.RotateKey(ctx, rotAdminExt.KeyID, entity.RotateKeyInput{ExpiresIn: &zero})
	if err != nil {
		t.Fatalf("admin RotateKey clear expiry failed: %v", err)
	}
	if rotAdminNoExp.ExpiresAt != nil {
		t.Errorf("expected nil ExpiresAt when expires_in=0, got %v", *rotAdminNoExp.ExpiresAt)
	}

	// 6. UpdateKey での期限変更・0 無期限化・負数エラー
	ttl90d := int64(90 * 24 * 3600)
	updated90d, err := uc.UpdateKey(ctx, rotAdminNoExp.KeyID, entity.UpdateKeyInput{ExpiresIn: &ttl90d})
	if err != nil {
		t.Fatalf("UpdateKey expires_in=90d failed: %v", err)
	}
	if updated90d.ExpiresAt == nil || updated90d.TTLSeconds != ttl90d {
		t.Errorf("expected 90d ExpiresAt and TTLSeconds, got ExpiresAt=%v, TTLSeconds=%d", updated90d.ExpiresAt, updated90d.TTLSeconds)
	}

	updatedNoExp, err := uc.UpdateKey(ctx, rotAdminNoExp.KeyID, entity.UpdateKeyInput{ExpiresIn: &zero})
	if err != nil {
		t.Fatalf("UpdateKey expires_in=0 failed: %v", err)
	}
	if updatedNoExp.ExpiresAt != nil || updatedNoExp.TTLSeconds != 0 {
		t.Errorf("expected cleared expiry, got ExpiresAt=%v, TTLSeconds=%d", updatedNoExp.ExpiresAt, updatedNoExp.TTLSeconds)
	}

	neg := int64(-10)
	if _, err := uc.UpdateKey(ctx, rotAdminNoExp.KeyID, entity.UpdateKeyInput{ExpiresIn: &neg}); !errors.Is(err, entity.ErrInvalidExpiresIn) {
		t.Errorf("expected ErrInvalidExpiresIn for negative expires_in, got %v", err)
	}
}
