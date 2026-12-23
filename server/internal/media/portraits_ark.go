package media

import (
	"context"
	"github.com/volcengine/volcengine-go-sdk/volcengine"
	"github.com/volcengine/volcengine-go-sdk/volcengine/credentials"
	"github.com/volcengine/volcengine-go-sdk/volcengine/session"
	"github.com/volcengine/volcengine-go-sdk/volcengine/universal"
	"golang.org/x/time/rate"
	"net/http"
	"time"
)

type portraitTransport struct {
	ctx       context.Context
	transport http.RoundTripper
}

func (t portraitTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Scheme != "https" || r.URL.Host != "ark.cn-beijing.volcengineapi.com" {
		return nil, ErrPortrait
	}
	return t.transport.RoundTrip(r.WithContext(t.ctx))
}
func arkPortraitReader(ak, sk string, transport http.RoundTripper) portraitReader {
	limiter := rate.NewLimiter(8, 1)
	return func(ctx context.Context, action string, input map[string]any) (portraitPage, error) {
		if action != "ListAssetGroups" && action != "ListAssets" || limiter.Wait(ctx) != nil {
			return portraitPage{}, ErrPortrait
		}
		client := &http.Client{Timeout: 10 * time.Second, Transport: portraitTransport{ctx, transport}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		cfg := volcengine.NewConfig().WithRegion("cn-beijing").WithEndpoint("https://ark.cn-beijing.volcengineapi.com").WithCredentials(credentials.NewStaticCredentials(ak, sk, "")).WithHTTPClient(client).WithMaxRetries(0)
		sess, err := session.NewSession(cfg)
		if err != nil {
			return portraitPage{}, ErrPortrait
		}
		var page portraitPage
		err = universal.New(sess).DoCallWithType(universal.RequestUniversal{ServiceName: "ark", Action: action, Version: "2024-01-01", HttpMethod: universal.POST, ContentType: universal.ApplicationJSON}, &input, &page)
		if err != nil {
			return portraitPage{}, ErrPortrait
		}
		return page, nil
	}
}
