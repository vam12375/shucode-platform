package apiapp

import (
	"github.com/gin-gonic/gin"

	"github.com/vam12375/shucode-platform/server/internal/crypto"
)

// PasswordKDFGate 限制同一 API 实例内同时执行 scrypt 口令 KDF（登录校验、改密、注册、建号、重哈希等）的并发数。
//
// 限流桶限制的是"每分钟多少次"，挡不住攻击者在窗口内一次性并发 50 个请求：
// 每个请求仍会各跑一次 scrypt（16 MiB+），CPU 与内存会被瞬间打满。这里用非阻塞信号量把
// 同时进行的高成本 KDF 限制在固定槽位内，槽位耗尽直接 429，而不是排队。
type PasswordKDFGate struct {
	slots chan struct{}
}

// LoginGate 保留旧类型名兼容既有调用与测试。
type LoginGate = PasswordKDFGate

func NewPasswordKDFGate(maxConcurrent int) *PasswordKDFGate {
	if maxConcurrent <= 0 {
		return nil
	}
	return &PasswordKDFGate{slots: make(chan struct{}, maxConcurrent)}
}

func NewLoginGate(maxConcurrent int) *LoginGate {
	return NewPasswordKDFGate(maxConcurrent)
}

func (g *PasswordKDFGate) TryAcquire() bool {
	if g == nil {
		return true
	}
	select {
	case g.slots <- struct{}{}:
		return true
	default:
		return false
	}
}

func (g *PasswordKDFGate) Release() {
	if g == nil {
		return
	}
	select {
	case <-g.slots:
	default:
	}
}

func (deps *Deps) passwordKDFGate() *PasswordKDFGate {
	if deps == nil {
		return nil
	}
	if deps.PasswordKDFGate != nil {
		return deps.PasswordKDFGate
	}
	return deps.LoginGate
}

func hashPasswordWithGate(deps *Deps, password string) (hash string, busy bool, err error) {
	gate := deps.passwordKDFGate()
	if !gate.TryAcquire() {
		return "", true, nil
	}
	defer gate.Release()
	hash, err = crypto.HashPassword(password)
	return hash, false, err
}

func verifyPasswordWithGate(deps *Deps, password, stored string) (valid bool, busy bool) {
	gate := deps.passwordKDFGate()
	if !gate.TryAcquire() {
		return false, true
	}
	defer gate.Release()
	return crypto.VerifyPassword(password, stored), false
}

// changePasswordWithGate 在单个门控槽位内顺序完成旧密码校验与新密码哈希，避免改密请求双倍占用 KDF 并发槽。
func changePasswordWithGate(deps *Deps, current, stored, next string) (valid bool, hash string, busy bool, err error) {
	gate := deps.passwordKDFGate()
	if !gate.TryAcquire() {
		return false, "", true, nil
	}
	defer gate.Release()
	if !crypto.VerifyPassword(current, stored) {
		return false, "", false, nil
	}
	hash, err = crypto.HashPassword(next)
	return true, hash, false, err
}

func writePasswordKDFBusy(c *gin.Context) {
	c.Header("Retry-After", "1")
	c.JSON(429, fail(429, "当前验证请求较多，请稍后重试"))
}
