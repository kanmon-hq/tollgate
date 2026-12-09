package usecase

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/kanmon-hq/tollgate/internal/domain/entity"
	"github.com/kanmon-hq/tollgate/internal/domain/repository"
)

type KeyUsecase struct {
	repo       repository.KeyRepository
	hashSecret string
}

func NewKeyUsecase(repo repository.KeyRepository, hashSecret string) *KeyUsecase {
	return &KeyUsecase{
		repo:       repo,
		hashSecret: hashSecret,
	}
}

const (
	RawKeyPrefix                  = "tlge-live-"
	KeyPrefixLength               = len(RawKeyPrefix) + 4 // 例: "tlge-live-8f9c" (14文字)
	MaxSelfRotateGracePeriodHours = 168                   // セルフ・ローテーションの最大猶予期間 (7日間)
)

// ExtractKeyPrefix は安全にプレフィックス部分を抽出する
func ExtractKeyPrefix(rawKey string) string {
	if len(rawKey) < KeyPrefixLength {
		return rawKey
	}
	return rawKey[:KeyPrefixLength]
}

// GenerateRawKey は安全な暗号乱数を用いて "tlge-live-<32文字hex>" 形式の平文キーを生成する
func GenerateRawKey() (string, error) {
	bytes := make([]byte, 16)
	if _, err := rand.Read(bytes); err != nil {
		return "", fmt.Errorf("crypto rand read error: %w", err)
	}
	return fmt.Sprintf("%s%s", RawKeyPrefix, hex.EncodeToString(bytes)), nil
}

// HashKey は平文キーの HMAC-SHA256 ダイジェスト文字列を生成する
func HashKey(rawKey, secret string) (string, error) {
	if strings.TrimSpace(secret) == "" {
		return "", errors.New("API_KEY_HASH_SECRET is not configured")
	}

	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(rawKey))
	return hex.EncodeToString(mac.Sum(nil)), nil
}

// CreateKey は新しい API キーを発行し、DynamoDB にハッシュを保存した上で平文キーを1度だけ返却する
func (u *KeyUsecase) CreateKey(ctx context.Context, input entity.CreateKeyInput) (*entity.CreateKeyOutput, error) {
	if err := input.Validate(); err != nil {
		return nil, err
	}

	rawKey, err := GenerateRawKey()
	if err != nil {
		return nil, err
	}

	keyHash, err := HashKey(rawKey, u.hashSecret)
	if err != nil {
		return nil, err
	}
	keyID := uuid.New().String()
	keyPrefix := ExtractKeyPrefix(rawKey)

	rpm := input.RateLimitRPM
	if rpm <= 0 {
		rpm = 600
	}

	if input.ExpiresIn < 0 {
		return nil, entity.ErrInvalidExpiresIn
	}

	now := time.Now().UTC()
	nowStr := now.Format(time.RFC3339)
	monthStr := now.Format("2006-01")

	var expiresAt *int64
	if input.ExpiresIn > 0 {
		exp := now.Add(time.Duration(input.ExpiresIn) * time.Second).Unix()
		expiresAt = &exp
	}

	apiKey := &entity.APIKey{
		PK:                "KEY#" + keyHash,
		KeyID:             keyID,
		KeyPrefix:         keyPrefix,
		Name:              input.Name,
		TenantID:          input.TenantID,
		ServiceID:         input.ServiceID,
		Scopes:            input.Scopes,
		RateLimitRPM:      rpm,
		MonthlyQuota:      input.MonthlyQuota,
		CurrentMonthUsage: 0,
		CurrentMonth:      monthStr,
		Status:            entity.StatusActive,
		IsActive:          true,
		AllowSelfRotate:   input.AllowSelfRotate,
		ExpiresAt:         expiresAt,
		TTLSeconds:        input.ExpiresIn,
		ItemType:          "KEY",
		CreatedAt:         nowStr,
		UpdatedAt:         nowStr,
	}

	if err := u.repo.PutKey(ctx, apiKey); err != nil {
		return nil, fmt.Errorf("failed to save api key: %w", err)
	}

	return &entity.CreateKeyOutput{
		APIKey: *apiKey,
		RawKey: rawKey,
	}, nil
}

// ListKeys は指定テナントのキー一覧を取得する (後方互換)
func (u *KeyUsecase) ListKeys(ctx context.Context, tenantID string) ([]*entity.APIKey, error) {
	return u.repo.ListKeysByTenant(ctx, tenantID)
}

// ListKeysPaged はページネーションに対応したキー一覧を取得する
func (u *KeyUsecase) ListKeysPaged(ctx context.Context, params entity.ListKeysParams) (*entity.ListKeysResult, error) {
	return u.repo.ListKeys(ctx, params)
}

// GetStats は指定テナント・サービス (空文字の場合は全件) の統計サマリーを取得する
func (u *KeyUsecase) GetStats(ctx context.Context, tenantID, serviceID string) (*entity.KeyStats, error) {
	return u.repo.GetStats(ctx, tenantID, serviceID)
}

// GetKey は KeyID でキー詳細を取得する
func (u *KeyUsecase) GetKey(ctx context.Context, keyID string) (*entity.APIKey, error) {
	key, err := u.repo.GetKeyByID(ctx, keyID)
	if err != nil {
		return nil, err
	}
	if key == nil {
		return nil, fmt.Errorf("key not found: %s", keyID)
	}
	return key, nil
}

// UpdateKey はキー設定値 (名前、スコープ、RPM、月間クォータ、自己ローテーション許可、有効期限) を更新する
func (u *KeyUsecase) UpdateKey(ctx context.Context, keyID string, input entity.UpdateKeyInput) (*entity.APIKey, error) {
	if input.ExpiresIn != nil {
		if *input.ExpiresIn < 0 {
			return nil, entity.ErrInvalidExpiresIn
		}
		if *input.ExpiresIn == 0 {
			zero := int64(0)
			input.ExpiresAt = &zero
			input.TTLSeconds = &zero
		} else {
			ttl := *input.ExpiresIn
			exp := time.Now().UTC().Add(time.Duration(ttl) * time.Second).Unix()
			input.ExpiresAt = &exp
			input.TTLSeconds = &ttl
		}
	} else if input.ExpiresAt != nil {
		if *input.ExpiresAt < 0 {
			return nil, entity.ErrInvalidExpiresIn
		}
		if *input.ExpiresAt == 0 {
			zero := int64(0)
			input.TTLSeconds = &zero
		} else {
			ttl := max(int64(0), *input.ExpiresAt-time.Now().UTC().Unix())
			input.TTLSeconds = &ttl
		}
	}

	key, err := u.GetKey(ctx, keyID)
	if err != nil {
		return nil, err
	}

	keyHash := key.GetHash() // "KEY#" プレフィックスを除去
	return u.repo.UpdateKeySettings(ctx, keyHash, input)
}

// SuspendKey はキーを一時停止する (通信を即座に遮断)
func (u *KeyUsecase) SuspendKey(ctx context.Context, keyID string) (*entity.APIKey, error) {
	key, err := u.GetKey(ctx, keyID)
	if err != nil {
		return nil, err
	}

	keyHash := key.GetHash()
	if err := u.repo.UpdateKeyStatus(ctx, keyHash, entity.StatusSuspended, false); err != nil {
		return nil, err
	}
	key.Status = entity.StatusSuspended
	key.IsActive = false
	return key, nil
}

// ResumeKey は一時停止中のキーを再開する
func (u *KeyUsecase) ResumeKey(ctx context.Context, keyID string) (*entity.APIKey, error) {
	key, err := u.GetKey(ctx, keyID)
	if err != nil {
		return nil, err
	}

	keyHash := key.GetHash()
	if err := u.repo.UpdateKeyStatus(ctx, keyHash, entity.StatusActive, true); err != nil {
		return nil, err
	}
	key.Status = entity.StatusActive
	key.IsActive = true
	return key, nil
}

// RotateKey はゼロダウンタイム・キーローテーションを実行する
func (u *KeyUsecase) RotateKey(ctx context.Context, keyID string, input entity.RotateKeyInput) (*entity.RotateKeyOutput, error) {
	key, err := u.GetKey(ctx, keyID)
	if err != nil {
		return nil, err
	}
	if key.Status != entity.StatusActive {
		return nil, entity.ErrKeyNotActiveForRotation
	}

	hours := input.GracePeriodHours
	if hours <= 0 {
		hours = 24
	}
	updateExp, newExpiresAt, newTTL, err := resolveRotatedExpiration(key, input.ExpiresIn, false)
	if err != nil {
		return nil, err
	}
	return u.issueRotatedKey(ctx, key.GetHash(), key.ExpiresAt, hours, updateExp, newExpiresAt, newTTL)
}

// resolveValidSelfKey は平文 API キーを検証し、未失効・未期限切れのキー情報とそのハッシュを返す
func (u *KeyUsecase) resolveValidSelfKey(ctx context.Context, rawKey string) (string, *entity.APIKey, error) {
	trimmedKey := strings.TrimSpace(rawKey)
	if trimmedKey == "" {
		return "", nil, entity.ErrInvalidAPIKey
	}

	keyHash, err := HashKey(trimmedKey, u.hashSecret)
	if err != nil {
		return "", nil, err
	}

	key, err := u.repo.GetKeyByHash(ctx, keyHash)
	if err != nil {
		return "", nil, err
	}
	if key == nil {
		return "", nil, entity.ErrInvalidAPIKey
	}

	if key.ExpiresAt != nil && *key.ExpiresAt < time.Now().Unix() {
		return "", nil, entity.ErrInvalidAPIKey
	}
	if key.Status == entity.StatusRotating && key.Rotation != nil && time.Now().After(key.Rotation.GracePeriodExpiresAt) {
		return "", nil, entity.ErrInvalidAPIKey
	}
	if !key.IsActive || key.Status == entity.StatusSuspended || key.Status == entity.StatusRevoked {
		return "", nil, entity.ErrInvalidAPIKey
	}

	return keyHash, key, nil
}

// GetSelfKey は現行 API キー自身のメタデータを取得する (内部ハッシュはマスクして返却)
func (u *KeyUsecase) GetSelfKey(ctx context.Context, rawKey string) (*entity.APIKey, error) {
	_, key, err := u.resolveValidSelfKey(ctx, rawKey)
	if err != nil {
		return nil, err
	}

	copied := *key
	if copied.Rotation != nil {
		rm := *copied.Rotation
		rm.OldKeyHash = ""
		copied.Rotation = &rm
	}
	return &copied, nil
}

// SelfRotateKey は現行 API キー自身によるゼロダウンタイム・セルフ・ローテーションを実行する
func (u *KeyUsecase) SelfRotateKey(ctx context.Context, rawKey string, input entity.SelfRotateKeyInput) (*entity.RotateKeyOutput, error) {
	oldKeyHash, key, err := u.resolveValidSelfKey(ctx, rawKey)
	if err != nil {
		return nil, err
	}

	if key.Status == entity.StatusRotating {
		return nil, entity.ErrKeyNotActiveForRotation
	}
	if key.Status != entity.StatusActive {
		return nil, entity.ErrInvalidAPIKey
	}
	if !key.AllowSelfRotate {
		return nil, entity.ErrSelfRotateNotAllowed
	}

	hours := input.GracePeriodHours
	if hours == 0 {
		hours = 24
	}
	if hours < 0 || hours > MaxSelfRotateGracePeriodHours {
		return nil, entity.ErrInvalidGracePeriod
	}

	updateExp, newExpiresAt, newTTL, err := resolveRotatedExpiration(key, input.ExpiresIn, true)
	if err != nil {
		return nil, err
	}

	return u.issueRotatedKey(ctx, oldKeyHash, key.ExpiresAt, hours, updateExp, newExpiresAt, newTTL)
}

// SelfRevokeKey はローテーション移行中の旧 API キー自身による即時失効を実行する (rotating 中の旧キーのみ許可)
func (u *KeyUsecase) SelfRevokeKey(ctx context.Context, rawKey string) (*entity.SelfRevokeKeyOutput, error) {
	keyHash, key, err := u.resolveValidSelfKey(ctx, rawKey)
	if err != nil {
		return nil, err
	}

	if key.Status != entity.StatusRotating {
		return nil, entity.ErrSelfRevokeNotAllowed
	}

	if err := u.repo.UpdateKeyStatus(ctx, keyHash, entity.StatusRevoked, false); err != nil {
		return nil, err
	}

	return &entity.SelfRevokeKeyOutput{
		KeyID:     key.KeyID,
		KeyPrefix: key.KeyPrefix,
		Status:    string(entity.StatusRevoked),
		Message:   "key revoked successfully",
	}, nil
}

func resolveRotatedExpiration(oldKey *entity.APIKey, reqExpiresIn *int64, isSelfRotate bool) (update bool, newExpiresAt *int64, newTTL int64, err error) {
	effectiveTTL := oldKey.TTLSeconds
	if effectiveTTL <= 0 && oldKey.ExpiresAt != nil {
		if createdAt, parseErr := time.Parse(time.RFC3339, oldKey.CreatedAt); parseErr == nil && *oldKey.ExpiresAt > createdAt.Unix() {
			effectiveTTL = *oldKey.ExpiresAt - createdAt.Unix()
		}
	}

	nowUnix := time.Now().UTC().Unix()
	if reqExpiresIn != nil {
		if *reqExpiresIn < 0 {
			return false, nil, 0, entity.ErrInvalidExpiresIn
		}
		if isSelfRotate && oldKey.ExpiresAt != nil {
			if *reqExpiresIn == 0 || (effectiveTTL > 0 && *reqExpiresIn > effectiveTTL) {
				return false, nil, 0, entity.ErrInvalidExpiresIn
			}
		}
		if *reqExpiresIn == 0 {
			return true, nil, 0, nil
		}
		exp := nowUnix + *reqExpiresIn
		return true, &exp, *reqExpiresIn, nil
	}

	if oldKey.ExpiresAt == nil {
		return false, nil, 0, nil
	}
	if effectiveTTL > 0 {
		exp := nowUnix + effectiveTTL
		return true, &exp, effectiveTTL, nil
	}
	return false, oldKey.ExpiresAt, 0, nil
}

func (u *KeyUsecase) issueRotatedKey(ctx context.Context, oldKeyHash string, oldExpiresAt *int64, gracePeriodHours int, updateExpires bool, newExpiresAt *int64, newTTLSeconds int64) (*entity.RotateKeyOutput, error) {
	newRawKey, err := GenerateRawKey()
	if err != nil {
		return nil, err
	}
	newKeyHash, err := HashKey(newRawKey, u.hashSecret)
	if err != nil {
		return nil, err
	}
	newKeyID := uuid.New().String()
	newPrefix := ExtractKeyPrefix(newRawKey)
	graceExpires := time.Now().UTC().Add(time.Duration(gracePeriodHours) * time.Hour)

	_, err = u.repo.RotateKey(ctx, entity.RotateKeyParams{
		OldKeyHash:           oldKeyHash,
		NewKeyID:             newKeyID,
		NewKeyHash:           newKeyHash,
		NewKeyPrefix:         newPrefix,
		GracePeriodExpiresAt: graceExpires,
		UpdateExpires:        updateExpires,
		NewExpiresAt:         newExpiresAt,
		NewTTLSeconds:        newTTLSeconds,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to rotate key: %w", err)
	}

	outExpiresAt := oldExpiresAt
	if updateExpires {
		outExpiresAt = newExpiresAt
	}

	return &entity.RotateKeyOutput{
		KeyID:                newKeyID,
		KeyPrefix:            newPrefix,
		NewRawKey:            newRawKey,
		GracePeriodExpiresAt: graceExpires,
		ExpiresAt:            outExpiresAt,
	}, nil
}

// DeleteKey はキーを完全削除する
func (u *KeyUsecase) DeleteKey(ctx context.Context, keyID string) error {
	key, err := u.GetKey(ctx, keyID)
	if err != nil {
		return err
	}
	keyHash := key.GetHash()
	return u.repo.DeleteKey(ctx, keyHash)
}

// RevokeTenantKeys はテナントに紐づくすべてのキーを一括失効する (要件 T-4, C-4: 冪等性保証)
func (u *KeyUsecase) RevokeTenantKeys(ctx context.Context, tenantID string) (*entity.RevokeTenantKeysOutput, error) {
	trimmed := strings.TrimSpace(tenantID)
	if trimmed == "" {
		return nil, errors.New("tenant_id is required")
	}

	count, err := u.repo.RevokeKeysByTenantID(ctx, trimmed)
	if err != nil {
		return nil, fmt.Errorf("failed to revoke keys for tenant %s: %w", trimmed, err)
	}

	return &entity.RevokeTenantKeysOutput{
		TenantID:     trimmed,
		RevokedCount: count,
		Status:       "revoked",
	}, nil
}


