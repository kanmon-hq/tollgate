package sqlrepo_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/kanmon-hq/tollgate/internal/domain/entity"
	"github.com/kanmon-hq/tollgate/internal/infrastructure/sqlrepo"
	_ "modernc.org/sqlite"
)

func setupTestSQLite(t *testing.T) *sqlrepo.SQLRepository {
	t.Helper()
	repo, err := sqlrepo.NewSQLiteRepository(context.Background(), ":memory:")
	if err != nil {
		t.Fatalf("failed to create sqlite repo: %v", err)
	}
	return repo
}

func TestSQLRepository_CRUD(t *testing.T) {
	ctx := context.Background()
	repo := setupTestSQLite(t)

	nowStr := time.Now().UTC().Format(time.RFC3339)
	key := &entity.APIKey{
		PK:                "KEY#hash123",
		KeyID:             "key_abc",
		KeyPrefix:         "tg_live_",
		Name:              "Test Key",
		TenantID:          "tenant_1",
		ServiceID:         "svc_1",
		Scopes:            []string{"read:users", "write:users"},
		Status:            entity.StatusActive,
		IsActive:          true,
		RateLimitRPM:      60,
		MonthlyQuota:      1000,
		CurrentMonth:      "2026-09",
		CurrentMonthUsage: 0,
		ExpiresAt:         nil,
		Rotation:          nil,
		LastUsedAt:        nil,
		CreatedAt:         nowStr,
		UpdatedAt:         nowStr,
	}

	// 1. PutKey
	if err := repo.PutKey(ctx, key); err != nil {
		t.Fatalf("PutKey failed: %v", err)
	}

	// 2. GetKeyByHash
	gotByHash, err := repo.GetKeyByHash(ctx, "hash123")
	if err != nil {
		t.Fatalf("GetKeyByHash failed: %v", err)
	}
	if gotByHash == nil || gotByHash.KeyID != key.KeyID || gotByHash.TenantID != key.TenantID || len(gotByHash.Scopes) != 2 {
		t.Fatalf("unexpected key data: %+v", gotByHash)
	}

	// 3. GetKeyByID
	gotByID, err := repo.GetKeyByID(ctx, "key_abc")
	if err != nil {
		t.Fatalf("GetKeyByID failed: %v", err)
	}
	if gotByID == nil || gotByID.PK != key.PK {
		t.Fatalf("unexpected key by id: %+v", gotByID)
	}

	// 4. ListKeysByTenant
	keys, err := repo.ListKeysByTenant(ctx, "tenant_1")
	if err != nil {
		t.Fatalf("ListKeysByTenant failed: %v", err)
	}
	if len(keys) != 1 {
		t.Fatalf("expected 1 key, got len=%d", len(keys))
	}

	// 5. UpdateKeySettings
	newName := "Updated Key"
	newRPM := 120
	updated, err := repo.UpdateKeySettings(ctx, "hash123", entity.UpdateKeyInput{
		Name:         &newName,
		RateLimitRPM: &newRPM,
	})
	if err != nil {
		t.Fatalf("UpdateKeySettings failed: %v", err)
	}
	if updated.Name != "Updated Key" || updated.RateLimitRPM != 120 {
		t.Fatalf("update not reflected: %+v", updated)
	}

	// 6. UpdateLastUsedAt
	usedTime := time.Now().UTC().Truncate(time.Second)
	if err := repo.UpdateLastUsedAt(ctx, "hash123", usedTime); err != nil {
		t.Fatalf("UpdateLastUsedAt failed: %v", err)
	}
	afterUsed, err := repo.GetKeyByHash(ctx, "hash123")
	if err != nil {
		t.Fatalf("GetKeyByHash failed: %v", err)
	}
	if afterUsed.LastUsedAt == nil || !afterUsed.LastUsedAt.Equal(usedTime) {
		t.Fatalf("last_used_at mismatch: got %v, want %v", afterUsed.LastUsedAt, usedTime)
	}

	// 7. IncrementMonthlyUsage
	usage1, err := repo.IncrementMonthlyUsage(ctx, "hash123", "2026-09", 1)
	if err != nil {
		t.Fatalf("IncrementMonthlyUsage failed: %v", err)
	}
	if usage1 != 1 {
		t.Fatalf("expected usage 1, got %d", usage1)
	}

	usage2, err := repo.IncrementMonthlyUsage(ctx, "hash123", "2026-09", 1)
	if err != nil {
		t.Fatalf("IncrementMonthlyUsage 2 failed: %v", err)
	}
	if usage2 != 2 {
		t.Fatalf("expected usage 2, got %d", usage2)
	}

	// 月が変わった時のリセット
	usageMonth2, err := repo.IncrementMonthlyUsage(ctx, "hash123", "2026-10", 1)
	if err != nil {
		t.Fatalf("IncrementMonthlyUsage new month failed: %v", err)
	}
	if usageMonth2 != 1 {
		t.Fatalf("expected reset usage 1, got %d", usageMonth2)
	}

	// 8. UpdateKeyStatus (Revoke)
	if err := repo.UpdateKeyStatus(ctx, "hash123", entity.StatusRevoked, false); err != nil {
		t.Fatalf("UpdateKeyStatus failed: %v", err)
	}
	revoked, err := repo.GetKeyByHash(ctx, "hash123")
	if err != nil {
		t.Fatalf("GetKeyByHash failed: %v", err)
	}
	if revoked.Status != entity.StatusRevoked || revoked.IsActive {
		t.Fatalf("key not revoked properly: %+v", revoked)
	}

	// 9. RotateKey
	rotated, err := repo.RotateKey(ctx, entity.RotateKeyParams{
		OldKeyHash:           "hash123",
		NewKeyID:             "key_abc_rotated",
		NewKeyHash:           "hash456",
		NewKeyPrefix:         "tg_live_new",
		GracePeriodExpiresAt: time.Now().Add(24 * time.Hour),
	})
	if err != nil {
		t.Fatalf("RotateKey failed: %v", err)
	}
	if rotated.KeyID != "key_abc_rotated" || rotated.KeyPrefix != "tg_live_new" || rotated.Status != entity.StatusActive {
		t.Fatalf("RotateKey unexpected return: %+v", rotated)
	}

	// 旧キーが rotating になっており rotation_meta があること、新旧とも個別の key_id で取得できることを確認
	oldKeyAfterRotate, err := repo.GetKeyByHash(ctx, "hash123")
	if err != nil {
		t.Fatalf("GetKeyByHash old key failed: %v", err)
	}
	if oldKeyAfterRotate.Status != entity.StatusRotating || oldKeyAfterRotate.Rotation == nil || oldKeyAfterRotate.Rotation.OldKeyHash != "hash123" {
		t.Fatalf("old key after rotate invalid: %+v", oldKeyAfterRotate)
	}
	if gotOldByID, err := repo.GetKeyByID(ctx, "key_abc"); err != nil || gotOldByID == nil || gotOldByID.Status != entity.StatusRotating {
		t.Fatalf("expected old rotating key via GetKeyByID, got %+v, err=%v", gotOldByID, err)
	}
	if gotNewByID, err := repo.GetKeyByID(ctx, "key_abc_rotated"); err != nil || gotNewByID == nil || gotNewByID.Status != entity.StatusActive {
		t.Fatalf("expected new active key via GetKeyByID, got %+v, err=%v", gotNewByID, err)
	}

	// 10. DeleteKey (旧キー削除後も新キーが active で残ること)
	if err := repo.DeleteKey(ctx, "hash123"); err != nil {
		t.Fatalf("DeleteKey failed: %v", err)
	}
	delCheck, err := repo.GetKeyByHash(ctx, "hash123")
	if err != nil {
		t.Fatalf("GetKeyByHash after delete failed: %v", err)
	}
	if delCheck != nil {
		t.Fatalf("expected nil after delete, got %+v", delCheck)
	}
	remainedNew, err := repo.GetKeyByID(ctx, "key_abc_rotated")
	if err != nil || remainedNew == nil || remainedNew.Status != entity.StatusActive {
		t.Fatalf("expected new active key to remain after old key delete, got %+v, err=%v", remainedNew, err)
	}

	// 11. Ping
	if err := repo.Ping(ctx); err != nil {
		t.Fatalf("Ping failed: %v", err)
	}

	// 12. RotateKey on missing key
	_, err = repo.RotateKey(ctx, entity.RotateKeyParams{
		OldKeyHash: "missing",
		NewKeyHash: "new",
	})
	if err == nil {
		t.Fatalf("expected error on rotating missing key")
	}

	// 13. PutKey and GetKey with nil nullable fields
	nilKey := &entity.APIKey{
		PK:           "KEY#nilhash",
		KeyID:        "key_nil",
		Name:         "Nil Fields Key",
		TenantID:     "tenant_2",
		Scopes:       nil, // nil scopes
		Status:       entity.StatusActive,
		IsActive:     true,
		RateLimitRPM: 100,
		MonthlyQuota: 0,
		CurrentMonth: "2026-09",
		ExpiresAt:    nil,
		Rotation:     nil,
		LastUsedAt:   nil,
		CreatedAt:    nowStr,
		UpdatedAt:    nowStr,
	}
	if err := repo.PutKey(ctx, nilKey); err != nil {
		t.Fatalf("PutKey with nil fields failed: %v", err)
	}
	gotNilKey, err := repo.GetKeyByHash(ctx, "nilhash")
	if err != nil || gotNilKey == nil {
		t.Fatalf("GetKeyByHash nilKey failed: %v", err)
	}
	if len(gotNilKey.Scopes) != 0 || gotNilKey.ExpiresAt != nil || gotNilKey.Rotation != nil {
		t.Errorf("expected empty scopes and nil rotation/expiresAt")
	}

	// 14. UpdateKeySettings with Scopes and MonthlyQuota
	scopes := []string{"test:scope"}
	quota := int64(9999)
	updatedSettings, err := repo.UpdateKeySettings(ctx, "nilhash", entity.UpdateKeyInput{
		Scopes:       &scopes,
		MonthlyQuota: &quota,
	})
	if err != nil || updatedSettings.MonthlyQuota != 9999 || len(updatedSettings.Scopes) != 1 {
		t.Errorf("UpdateKeySettings partial update failed: %+v", updatedSettings)
	}
}

func TestSQLRepository_AllowSelfRotateAndAutoMigrateCompatibility(t *testing.T) {
	ctx := context.Background()
	repo := setupTestSQLite(t)

	nowStr := time.Now().UTC().Format(time.RFC3339)
	key := &entity.APIKey{
		PK:              "KEY#selfrot1",
		KeyID:           "key_self_1",
		KeyPrefix:       "tlge-live-s1",
		Name:            "Self Rot Key",
		ServiceID:       "svc_self",
		Scopes:          []string{"llm:*"},
		Status:          entity.StatusActive,
		IsActive:        true,
		AllowSelfRotate: true,
		CreatedAt:       nowStr,
		UpdatedAt:       nowStr,
	}
	if err := repo.PutKey(ctx, key); err != nil {
		t.Fatalf("PutKey failed: %v", err)
	}

	got, err := repo.GetKeyByHash(ctx, "selfrot1")
	if err != nil || got == nil || !got.AllowSelfRotate {
		t.Fatalf("expected AllowSelfRotate=true, got %+v, err=%v", got, err)
	}

	rotated, err := repo.RotateKey(ctx, entity.RotateKeyParams{
		OldKeyHash:           "selfrot1",
		NewKeyHash:           "selfrot2",
		NewKeyPrefix:         "tlge-live-s2",
		GracePeriodExpiresAt: time.Now().Add(24 * time.Hour),
	})
	if err != nil {
		t.Fatalf("RotateKey failed: %v", err)
	}
	if !rotated.AllowSelfRotate {
		t.Errorf("expected rotated key to inherit AllowSelfRotate=true")
	}

	disable := false
	updated, err := repo.UpdateKeySettings(ctx, "selfrot2", entity.UpdateKeyInput{
		AllowSelfRotate: &disable,
	})
	if err != nil || updated.AllowSelfRotate {
		t.Errorf("expected AllowSelfRotate=false after UpdateKeySettings, got %+v, err=%v", updated, err)
	}

	// 既存テーブル（allow_self_rotate カラムなし）に対する AutoMigrate 互換検証
	dbPath := filepath.Join(t.TempDir(), "legacy.db")
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open legacy db failed: %v", err)
	}
	_, err = rawDB.ExecContext(ctx, `
		CREATE TABLE api_keys (
			pk TEXT PRIMARY KEY,
			key_id TEXT NOT NULL,
			key_prefix TEXT NOT NULL DEFAULT '',
			name TEXT NOT NULL DEFAULT '',
			tenant_id TEXT NOT NULL DEFAULT '',
			service_id TEXT NOT NULL DEFAULT '',
			scopes TEXT NOT NULL DEFAULT '[]',
			status TEXT NOT NULL DEFAULT 'active',
			is_active INTEGER NOT NULL DEFAULT 1,
			rate_limit_rpm INTEGER NOT NULL DEFAULT 0,
			monthly_quota BIGINT NOT NULL DEFAULT 0,
			current_month TEXT NOT NULL DEFAULT '',
			current_month_usage BIGINT NOT NULL DEFAULT 0,
			expires_at BIGINT,
			rotation_meta TEXT,
			last_used_at TEXT,
			created_at TEXT NOT NULL DEFAULT '',
			updated_at TEXT NOT NULL DEFAULT ''
		);
		INSERT INTO api_keys (pk, key_id, service_id) VALUES ('KEY#legacy', 'kid-legacy', 'svc-legacy');
	`)
	if err != nil {
		_ = rawDB.Close()
		t.Fatalf("init legacy table failed: %v", err)
	}
	_ = rawDB.Close()

	migratedRepo, err := sqlrepo.NewSQLiteRepository(ctx, dbPath)
	if err != nil {
		t.Fatalf("NewSQLiteRepository migration failed: %v", err)
	}
	t.Cleanup(func() {
		_ = migratedRepo.Close()
	})
	legacyGot, err := migratedRepo.GetKeyByHash(ctx, "legacy")
	if err != nil || legacyGot == nil {
		t.Fatalf("GetKeyByHash on migrated legacy row failed: %v", err)
	}
	if legacyGot.AllowSelfRotate {
		t.Errorf("expected legacy row AllowSelfRotate to default false")
	}
	if legacyGot.TTLSeconds != 0 {
		t.Errorf("expected legacy row TTLSeconds to default 0, got %d", legacyGot.TTLSeconds)
	}
}

func TestSQLRepository_TTLSecondsAndExpiration(t *testing.T) {
	ctx := context.Background()
	repo := setupTestSQLite(t)

	nowStr := time.Now().UTC().Format(time.RFC3339)
	exp1 := time.Now().UTC().Add(24 * time.Hour).Unix()
	ttl1 := int64(24 * 3600)
	key := &entity.APIKey{
		PK:         "KEY#ttlhash1",
		KeyID:      "key_ttl_1",
		KeyPrefix:  "tlge-live-tt1",
		Name:       "TTL Key",
		ServiceID:  "svc_ttl",
		Scopes:     []string{"llm:*"},
		Status:     entity.StatusActive,
		IsActive:   true,
		ExpiresAt:  &exp1,
		TTLSeconds: ttl1,
		CreatedAt:  nowStr,
		UpdatedAt:  nowStr,
	}
	if err := repo.PutKey(ctx, key); err != nil {
		t.Fatalf("PutKey failed: %v", err)
	}

	got, err := repo.GetKeyByHash(ctx, "ttlhash1")
	if err != nil || got == nil {
		t.Fatalf("GetKeyByHash failed: %v", err)
	}
	if got.TTLSeconds != ttl1 || got.ExpiresAt == nil || *got.ExpiresAt != exp1 {
		t.Fatalf("unexpected TTL/ExpiresAt: got ttl=%d exp=%v", got.TTLSeconds, got.ExpiresAt)
	}

	// RotateKey で UpdateExpires 反映
	exp2 := time.Now().UTC().Add(48 * time.Hour).Unix()
	ttl2 := int64(48 * 3600)
	rotated, err := repo.RotateKey(ctx, entity.RotateKeyParams{
		OldKeyHash:           "ttlhash1",
		NewKeyHash:           "ttlhash2",
		NewKeyPrefix:         "tlge-live-tt2",
		GracePeriodExpiresAt: time.Now().Add(24 * time.Hour),
		UpdateExpires:        true,
		NewExpiresAt:         &exp2,
		NewTTLSeconds:        ttl2,
	})
	if err != nil {
		t.Fatalf("RotateKey failed: %v", err)
	}
	if rotated.TTLSeconds != ttl2 || rotated.ExpiresAt == nil || *rotated.ExpiresAt != exp2 {
		t.Errorf("expected rotated TTL=%d exp=%d, got ttl=%d exp=%v", ttl2, exp2, rotated.TTLSeconds, rotated.ExpiresAt)
	}

	// UpdateKeySettings で NULL 無期限化
	zero := int64(0)
	cleared, err := repo.UpdateKeySettings(ctx, "ttlhash2", entity.UpdateKeyInput{
		ExpiresAt:  &zero,
		TTLSeconds: &zero,
	})
	if err != nil {
		t.Fatalf("UpdateKeySettings clear failed: %v", err)
	}
	if cleared.ExpiresAt != nil || cleared.TTLSeconds != 0 {
		t.Errorf("expected nil ExpiresAt and 0 TTLSeconds, got exp=%v ttl=%d", cleared.ExpiresAt, cleared.TTLSeconds)
	}
}
