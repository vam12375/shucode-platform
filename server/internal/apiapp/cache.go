package apiapp

import (
	"context"
	"sync"
	"time"

	"github.com/vam12375/shucode-platform/server/internal/contracts"
	"github.com/vam12375/shucode-platform/server/internal/events"
	"github.com/vam12375/shucode-platform/server/internal/store"
)

const (
	defaultUserConfigCacheTTL   = 15 * time.Second
	defaultOpsDashboardCacheTTL = 15 * time.Second
	maxCachedETagEntries        = 8192
)

type userConfigCatalogSnapshot struct {
	models    []store.PlatformModelRecord
	protocols map[string]store.UpstreamProtocol
	configs   map[string][]byte
}

// APICache 提供控制面高频只读接口的事件驱动 + 短 TTL + singleflight 缓存：
// 1) /api/v1/client/user-config 的模型目录、协议与密钥有效性与规范化配置（避免 config.changed 广播引发惊群）；
// 2) /api/v1/client/configs 的公开配置快照；
// 3) /console/api/ops/dashboard 的预设周期（7d / 30d）快照与防惊群。
type APICache struct {
	userConfigTTL   time.Duration
	opsDashboardTTL time.Duration
	now             func() time.Time

	catalog       events.Snapshot[*userConfigCatalogSnapshot]
	clientConfigs events.Snapshot[map[string]any]

	dashMu     sync.Mutex
	dashboards map[string]*events.Snapshot[[]byte]

	cancelSub func()
	stopOnce  sync.Once
}

func NewAPICache(ctx context.Context, bus events.Bus, userConfigTTL, opsDashboardTTL time.Duration, now func() time.Time) *APICache {
	if userConfigTTL <= 0 {
		userConfigTTL = defaultUserConfigCacheTTL
	}
	if opsDashboardTTL <= 0 {
		opsDashboardTTL = defaultOpsDashboardCacheTTL
	}
	if now == nil {
		now = time.Now
	}
	c := &APICache{
		userConfigTTL:   userConfigTTL,
		opsDashboardTTL: opsDashboardTTL,
		now:             now,
		dashboards:      make(map[string]*events.Snapshot[[]byte]),
	}
	if bus != nil {
		ch, cancel := bus.Subscribe(ctx)
		c.cancelSub = cancel
		go c.listenEvents(ch)
	}
	return c
}

func (c *APICache) listenEvents(ch <-chan []string) {
	for domains := range ch {
		for _, domain := range domains {
			switch domain {
			case events.DomainModels, events.DomainProviders:
				c.InvalidateUserConfigCatalog()
			case events.DomainPlatformConfig, events.DomainReleases:
				c.InvalidateClientConfigs()
			}
		}
	}
}

func (c *APICache) Close() {
	if c == nil {
		return
	}
	c.stopOnce.Do(func() {
		if c.cancelSub != nil {
			c.cancelSub()
		}
	})
}

func (c *APICache) InvalidateUserConfigCatalog() {
	if c == nil {
		return
	}
	c.catalog.Invalidate()
}

func (c *APICache) InvalidateClientConfigs() {
	if c == nil {
		return
	}
	c.clientConfigs.Invalidate()
}

func (c *APICache) InvalidateOpsDashboards() {
	if c == nil {
		return
	}
	c.dashMu.Lock()
	for _, dashboard := range c.dashboards {
		dashboard.Invalidate()
	}
	c.dashMu.Unlock()
}

// GetUserConfigCatalog 返回共享的模型目录 + 协议可用性 + 规范化配置快照，
// 配合 singleflight 防止 SSE config.changed 广播触发海量客户端同时查库与重复 AES 解密。
func (c *APICache) GetUserConfigCatalog(ctx context.Context, deps *Deps) (*userConfigCatalogSnapshot, error) {
	return c.catalog.Get(ctx, c.now, c.userConfigTTL, 10*time.Second, func(loadCtx context.Context) (*userConfigCatalogSnapshot, error) {
		models, err := deps.Store.ListModels(loadCtx, false)
		if err != nil {
			return nil, err
		}
		allIDs := make([]string, len(models))
		for i := range models {
			allIDs[i] = models[i].ModelID
		}
		protocols, err := gatewayModelProtocols(loadCtx, deps, allIDs)
		if err != nil {
			return nil, err
		}
		configs := make(map[string][]byte, len(models))
		for i := range models {
			if len(models[i].ModelConfig) > 0 {
				configs[models[i].ModelID] = canonicalModelConfig(models[i].ModelConfig)
			}
		}
		return &userConfigCatalogSnapshot{models: models, protocols: protocols, configs: configs}, nil
	})
}

// GetClientConfigs 返回缓存的公开客户端配置信封。
func (c *APICache) GetClientConfigs(ctx context.Context, load func(context.Context) (contracts.BuildClientConfigsEnvelopeInput, error)) (map[string]any, error) {
	return c.clientConfigs.Get(ctx, c.now, c.userConfigTTL, 5*time.Second, func(loadCtx context.Context) (map[string]any, error) {
		input, err := load(loadCtx)
		if err != nil {
			return nil, err
		}
		return contracts.BuildClientConfigsEnvelope(input), nil
	})
}

// GetOpsDashboard 缓存预设周期（7d/30d）的运维总览 JSON 响应并通过 singleflight 防惊群。
func (c *APICache) GetOpsDashboard(ctx context.Context, key string, build func(context.Context) ([]byte, error)) ([]byte, error) {
	c.dashMu.Lock()
	dashboard := c.dashboards[key]
	if dashboard == nil {
		dashboard = &events.Snapshot[[]byte]{}
		c.dashboards[key] = dashboard
	}
	c.dashMu.Unlock()
	return dashboard.Get(ctx, c.now, c.opsDashboardTTL, 20*time.Second, build)
}
