package gwapp

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
)

const GatewayReadTimeout = 120 * time.Second

// net/http 读完小请求后才能及时感知排队中断连。大请求在获槽后读取，避免等待队列囤积多模态正文。
func admitGatewayCall(c *gin.Context, deps Deps, respond errorResponder, personal bool, maxBytes int64) (modelCaller, []byte, func(), bool) {
	caller, ok := authenticateModelCaller(c, deps, respond, personal)
	if !ok {
		return modelCaller{}, nil, nil, false
	}
	r := c.Request
	tooLarge := func() {
		respond(c, 413, "invalid_request_error", fmt.Sprintf("请求体超过 %d MiB 上限", maxBytes>>20))
	}
	if r.ContentLength > maxBytes {
		tooLarge()
		return modelCaller{}, nil, nil, false
	}
	r.Body = http.MaxBytesReader(c.Writer, r.Body, maxBytes)
	var raw []byte
	read := func() bool {
		var err error
		raw, err = readGatewayRequestBody(r)
		if err == nil {
			return true
		}
		var sizeErr *http.MaxBytesError
		if errors.As(err, &sizeErr) {
			tooLarge()
		} else {
			respond(c, 400, "invalid_request_error", "请求体读取失败")
		}
		return false
	}

	release := func() {}
	waited := false
	if deps.Admission != nil {
		const prefixLimit = 64 << 10
		if r.ContentLength >= 0 && r.ContentLength <= prefixLimit {
			if !read() {
				return modelCaller{}, nil, nil, false
			}
		} else if r.ContentLength < 0 {
			// 分块传输没有长度提示。只预读固定前缀，超出时获槽后再读剩余部分。
			prefix, err := io.ReadAll(io.LimitReader(r.Body, prefixLimit+1))
			if err != nil {
				respond(c, 400, "invalid_request_error", "请求体读取失败")
				return modelCaller{}, nil, nil, false
			}
			if len(prefix) <= prefixLimit {
				raw = prefix
			} else {
				r.Body = struct {
					io.Reader
					io.Closer
				}{io.MultiReader(bytes.NewReader(prefix), r.Body), r.Body}
			}
		}
		var err error
		release, waited, err = deps.Admission.AcquireWithWait(r.Context())
		if err != nil {
			if r.Context().Err() == nil {
				c.Header("Retry-After", "5")
				if errors.Is(err, ErrQueueFull) || errors.Is(err, ErrQueueTimeout) {
					respond(c, 429, "rate_limit_error", "网关繁忙，请稍后重试；请求未发送到上游")
				} else {
					deps.Logger.Warn("全局准入不可用，已阻止上游调用", "error", err)
					respond(c, 503, "api_error", "网关暂时不可用，请稍后重试")
				}
			}
			return modelCaller{}, nil, nil, false
		}
	}
	// 准入后任何失败（含提前返回和 panic）都必须归还槽位，只有成功时移交给处理器。
	transferred := false
	defer func() {
		if !transferred {
			release()
		}
	}()
	if raw == nil {
		if waited {
			// 排队时间不占客户端上传期限，未排队的请求保持原来的超时。
			_ = http.NewResponseController(c.Writer).SetReadDeadline(time.Now().Add(GatewayReadTimeout))
		}
		if !read() {
			return modelCaller{}, nil, nil, false
		}
	}
	if waited {
		// 等待期间凭据可能已吊销、消费归属可能已切换。禁止改用另一个账本扣费。
		fresh, valid := authenticateModelCaller(c, deps, respond, personal)
		if !valid {
			return modelCaller{}, nil, nil, false
		}
		if fresh.team.ID != caller.team.ID || fresh.userID != caller.userID {
			respond(c, 403, "permission_error", "消费账户已变更，请重新发起请求")
			return modelCaller{}, nil, nil, false
		}
		caller = fresh
	}
	if r.Context().Err() != nil {
		return modelCaller{}, nil, nil, false
	}
	transferred = true
	return caller, raw, release, true
}
