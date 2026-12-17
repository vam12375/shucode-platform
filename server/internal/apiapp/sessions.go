package apiapp

import (
	"context"
	"crypto/rand"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/vam12375/shucode-platform/server/internal/crypto"
	"github.com/vam12375/shucode-platform/server/internal/store"
)

// sessions.ts 的镜像:控制台与设备登录页共用 mendao_session cookie。

const sessionCookieName = "mendao_session"

const (
	sessionTTL           = 7 * 24 * time.Hour
	privilegedSessionTTL = 12 * time.Hour
)

func getCookieValue(c *gin.Context, name string) string {
	value, err := c.Cookie(name)
	if err != nil {
		return ""
	}
	return value
}

// readSessionUser:过期会话删除并返回 nil;touch last_seen;禁用账号返回 nil。
func readSessionUser(ctx context.Context, deps *Deps, c *gin.Context) (*store.UserRecord, error) {
	raw := getCookieValue(c, sessionCookieName)
	if raw == "" {
		return nil, nil
	}
	session, err := deps.Store.FindSession(ctx, crypto.HashToken(raw))
	if err != nil {
		return nil, err
	}
	if session == nil {
		return nil, nil
	}
	now := deps.Now()
	if !session.ExpiresAt.After(now) {
		if err := deps.Store.DeleteSession(ctx, session.TokenHash); err != nil {
			return nil, err
		}
		return nil, nil
	}
	// 空闲超时独立于绝对过期：被窃取的 Cookie 在用户离开后 30 分钟即失效，
	// 不再有整整 7 天/12 小时的可利用窗口。0 表示只按绝对时间判断。
	if deps.Env.SessionIdleTimeout > 0 && session.LastSeenAt.Add(deps.Env.SessionIdleTimeout).Before(now) {
		if err := deps.Store.DeleteSession(ctx, session.TokenHash); err != nil {
			return nil, err
		}
		return nil, nil
	}
	user, err := deps.Store.FindUserByID(ctx, session.UserID)
	if err != nil {
		return nil, err
	}
	if user == nil || user.DisabledAt != nil {
		return nil, nil
	}
	if user.Role == store.RoleRoot {
		state, _, err := readRootMFAState(ctx, deps, user.ID)
		if err != nil {
			return nil, err
		}
		cacheRootMFAState(c, state)
		// 删除旧会话不能覆盖并发签发窗口；安全版本不匹配的迟到会话也必须失效。
		if session.SecurityVersion != state.SecurityVersion {
			return nil, nil
		}
		cacheSessionSecurityProof(c, user.ID, session.SecurityVersion)
	}
	// 启用空闲超时时，必须记录每次请求的活动时间，否则最近一次请求可能被跳过并导致提前退出。
	if deps.Env.SessionIdleTimeout > 0 || now.Sub(session.LastSeenAt) >= time.Minute {
		if err := deps.Store.TouchSession(ctx, session.TokenHash, now); err != nil {
			return nil, err
		}
	}
	return user, nil
}

const sessionSecurityProofKey = "session.security-proof"

type sessionSecurityProof struct{ UserID, Version string }

func cacheSessionSecurityProof(c *gin.Context, userID, version string) {
	c.Set(sessionSecurityProofKey, sessionSecurityProof{UserID: userID, Version: version})
}

// 仅复制密码/MFA验证或有效会话实际证明过的版本，绝不能读取当前版本补发证明。
func loginWithSession(ctx context.Context, deps *Deps, c *gin.Context, user *store.UserRecord) error {
	// TS 生成 `${randomUUID()}.${Math.random().toString(36).slice(2)}` 形态;
	// token 是不透明凭据,这里保持同形态(uuid + 点 + 基 36 随机后缀)。
	suffixBytes := make([]byte, 8)
	if _, err := rand.Read(suffixBytes); err != nil {
		return err
	}
	token := uuid.NewString() + "." + base36(suffixBytes)
	securityVersion := ""
	if raw, exists := c.Get(sessionSecurityProofKey); exists {
		if proof, ok := raw.(sessionSecurityProof); ok && proof.UserID == user.ID {
			securityVersion = proof.Version
		}
	}
	ttl := sessionTTL
	if user.Role == store.RoleRoot || user.Role == store.RoleAdmin {
		ttl = privilegedSessionTTL
	}
	now := deps.Now()
	if err := deps.Store.CreateSession(ctx, store.SessionRecord{
		TokenHash:       crypto.HashToken(token),
		SecurityVersion: securityVersion,
		UserID:          user.ID,
		CreatedAt:       now,
		ExpiresAt:       now.Add(ttl),
		LastSeenAt:      now,
	}); err != nil {
		return err
	}
	c.SetSameSite(http.SameSiteLaxMode)
	c.SetCookie(sessionCookieName, token, int(ttl.Seconds()), "/", deps.Env.CookieDomain, deps.Env.SecureCookies, true)
	return nil
}

// rehashPasswordIfNeeded:登录成功后把旧工作因子的哈希升级为当前参数。
// 纳入全局 PasswordKDFGate；槽位满或写失败只告警，不影响本次登录。
func rehashPasswordIfNeeded(ctx context.Context, deps *Deps, user *store.UserRecord, password string) {
	if user == nil || !crypto.NeedsRehash(user.PasswordHash) {
		return
	}
	hash, busy, err := hashPasswordWithGate(deps, password)
	if busy {
		deps.Logger.Warn("口令重哈希跳过（KDF 并发槽位已满）", "userId", user.ID)
		return
	}
	if err != nil {
		deps.Logger.Warn("口令重哈希失败", "userId", user.ID, "error", err)
		return
	}
	if _, err := deps.Store.UpdateUser(ctx, user.ID, store.UpdateUserPatch{PasswordHash: &hash}); err != nil {
		deps.Logger.Warn("口令重哈希写库失败", "userId", user.ID, "error", err)
		return
	}
	user.PasswordHash = hash
}

func logoutSession(ctx context.Context, deps *Deps, c *gin.Context) error {
	raw := getCookieValue(c, sessionCookieName)
	if raw != "" {
		if err := deps.Store.DeleteSession(ctx, crypto.HashToken(raw)); err != nil {
			return err
		}
	}
	c.SetSameSite(http.SameSiteLaxMode)
	// MaxAge<0 立即过期等价 deleteCookie。
	c.SetCookie(sessionCookieName, "", -1, "/", deps.Env.CookieDomain, deps.Env.SecureCookies, true)
	return nil
}

func readBearerToken(c *gin.Context) string {
	header := strings.TrimSpace(c.GetHeader("authorization"))
	if len(header) >= 7 && strings.EqualFold(header[:7], "bearer ") {
		if token := strings.TrimSpace(header[7:]); token != "" {
			return token
		}
	}
	return strings.TrimSpace(c.GetHeader("x-api-key"))
}

type AuthenticatedDevice struct {
	User           *store.UserRecord
	Device         *store.DeviceTokenRecord
	PlaintextToken string // secretBox 缺失/解密失败时为空
	tokenDecrypted bool
}

// resolvePlaintextToken 按需延迟解密设备密文凭据，避免与 user-config 无关的高频接口在鉴权热路径重复执行 AES-GCM 解密。
func (a *AuthenticatedDevice) resolvePlaintextToken(deps *Deps) string {
	if a == nil || a.Device == nil {
		return ""
	}
	if a.tokenDecrypted {
		return a.PlaintextToken
	}
	a.tokenDecrypted = true
	if deps != nil && deps.SecretBox != nil {
		plaintext, decErr := deps.SecretBox.Decrypt(a.Device.TokenCiphertext)
		if decErr != nil {
			deps.Logger.Warn("设备 token 解密失败，user-config 将不携带凭据", "error", decErr)
		} else {
			a.PlaintextToken = plaintext
		}
	}
	return a.PlaintextToken
}

func authenticateDevice(ctx context.Context, deps *Deps, c *gin.Context) (*AuthenticatedDevice, error) {
	token := readBearerToken(c)
	if token == "" {
		return nil, nil
	}
	device, err := deps.Store.FindDeviceTokenByHash(ctx, crypto.HashToken(token))
	if err != nil {
		return nil, err
	}
	now := deps.Now()
	if device == nil || device.RevokedAt != nil ||
		device.Expired(now, deps.Env.DeviceTokenTTL) {
		return nil, nil
	}
	user, err := deps.Store.FindUserByID(ctx, device.UserID)
	if err != nil {
		return nil, err
	}
	if user == nil || user.DisabledAt != nil {
		return nil, nil
	}
	// 60s 写节流：同一设备 60s 内免除 TouchDeviceToken SQL 往返。
	if device.LastUsedAt == nil || now.Sub(*device.LastUsedAt) >= 60*time.Second {
		if err := deps.Store.TouchDeviceToken(ctx, device.ID, now); err != nil {
			return nil, err
		}
	}
	return &AuthenticatedDevice{User: user, Device: device}, nil
}

// StartExpirationSweeper:定期回收过期的登录流、分享投影与附件。
func StartExpirationSweeper(ctx context.Context, deps *Deps, interval time.Duration) {
	if interval <= 0 {
		return
	}
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-ticker.C:
				count, err := deps.Store.DeleteExpiredLoginFlows(ctx, now.Add(-time.Hour))
				if err != nil {
					deps.Logger.Warn("过期登录流清理失败", "error", err)
				} else if count > 0 {
					deps.Logger.Info("已清理过期登录流", slog.Int64("count", count))
				}
				count, err = deps.Store.DeleteExpiredConversationShares(ctx, now)
				if err != nil {
					deps.Logger.Warn("过期分享清理失败", "error", err)
				} else if count > 0 {
					deps.Logger.Info("已清理过期分享", slog.Int64("count", count))
				}
			}
		}
	}()
}

// base36:把随机字节编码为 [0-9a-z] 串(等价 Math.random().toString(36).slice(2) 的字符集与长度)。
func base36(buf []byte) string {
	const alphabet = "0123456789abcdefghijklmnopqrstuvwxyz"
	// 逐字节映射为两字符基 36(高位在前),长度稳定且熵足够。
	out := make([]byte, 0, len(buf)*2)
	for _, b := range buf {
		out = append(out, alphabet[b/36], alphabet[b%36])
	}
	return string(out)
}
