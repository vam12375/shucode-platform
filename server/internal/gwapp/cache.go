package gwapp

import (
	"context"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/vam12375/shucode-platform/server/internal/crypto"
	"github.com/vam12375/shucode-platform/server/internal/events"
	"github.com/vam12375/shucode-platform/server/internal/store"
	"github.com/vam12375/shucode-platform/server/internal/webtools"
)

const (
	defaultGatewayCacheTTL    = 30 * time.Second
	deviceTouchThrottleWindow = 60 * time.Second
	maxCachedTeamPolicies     = 4096
	maxTrackedTouchDevices    = 16384
)

type cachedProvider struct {
	record   store.UpstreamProviderRecord
	baseHost string
}

type catalogSnapshot struct {
	models          map[string]store.PlatformModelRecord
	enabledModels   []store.PlatformModelRecord
	routesByModel   map[string][]store.UpstreamRouteRecord
	providers       map[string]cachedProvider
	bindingsByModel map[string][]store.ModelProtocolBinding
}

type pricingSnapshotCache struct {
	doc     *store.PricingDocSnapshot
	byModel map[string]*store.PricingEntry
}

type webtoolsSnapshotCache struct {
	snapshot webtools.Snapshot
	err      error
}

type cachedTeamPolicy struct {
	loadedAt time.Time
	epoch    uint64
	policy   *store.TeamPolicyRecord
}

// GatewayConfigCache 维护网关只读低频元数据的不可变快照缓存：
// 通过 atomic.Pointer 零锁读取 + singleflight 防惊群 + events.Bus 实时失效 + 短 TTL 兜底，
// 将单请求热路径上的模型/路由/供应商/定价/团队策略/工具配置查询压缩至零 DB 往返。
type GatewayConfigCache struct {
	store     store.PlatformStore
	env       *Env
	secretBox *crypto.SecretBox
	ttl       time.Duration
	now       func() time.Time

	catalog  events.Snapshot[*catalogSnapshot]
	pricing  events.Snapshot[*pricingSnapshotCache]
	webtools events.Snapshot[webtoolsSnapshotCache]

	policyMu    sync.RWMutex
	policies    map[string]cachedTeamPolicy
	policyEpoch atomic.Uint64
	policySF    singleflight.Group

	touchMu       sync.Mutex
	deviceTouched map[string]time.Time

	cancelSub func()
	stopOnce  sync.Once
}

func NewGatewayConfigCache(
	ctx context.Context,
	st store.PlatformStore,
	env *Env,
	secretBox *crypto.SecretBox,
	bus events.Bus,
	ttl time.Duration,
	now func() time.Time,
) *GatewayConfigCache {
	if ttl <= 0 {
		ttl = defaultGatewayCacheTTL
	}
	if now == nil {
		now = time.Now
	}
	c := &GatewayConfigCache{
		store:         st,
		env:           env,
		secretBox:     secretBox,
		ttl:           ttl,
		now:           now,
		policies:      make(map[string]cachedTeamPolicy),
		deviceTouched: make(map[string]time.Time),
	}
	if bus != nil {
		ch, cancel := bus.Subscribe(ctx)
		c.cancelSub = cancel
		go c.listenEvents(ch)
	}
	return c
}

func (c *GatewayConfigCache) listenEvents(ch <-chan []string) {
	for domains := range ch {
		for _, domain := range domains {
			switch domain {
			case events.DomainModels:
				c.InvalidateCatalog()
			case events.DomainProviders:
				c.InvalidateCatalog()
				c.InvalidateWebtools()
			case events.DomainPlatformConfig:
				c.InvalidatePricing()
				c.InvalidateWebtools()
			case events.DomainTeams:
				c.InvalidateTeamPolicies()
			}
		}
	}
}

func (c *GatewayConfigCache) Close() {
	if c == nil {
		return
	}
	c.stopOnce.Do(func() {
		if c.cancelSub != nil {
			c.cancelSub()
		}
	})
}

func (c *GatewayConfigCache) InvalidateCatalog() {
	if c == nil {
		return
	}
	c.catalog.Invalidate()
}

func (c *GatewayConfigCache) InvalidatePricing() {
	if c == nil {
		return
	}
	c.pricing.Invalidate()
}

func (c *GatewayConfigCache) InvalidateWebtools() {
	if c == nil {
		return
	}
	c.webtools.Invalidate()
}

func (c *GatewayConfigCache) InvalidateTeamPolicies() {
	if c == nil {
		return
	}
	c.policyMu.Lock()
	c.policyEpoch.Add(1)
	clear(c.policies)
	c.policyMu.Unlock()
}

func (c *GatewayConfigCache) fresh(loadedAt time.Time) bool {
	return c.now().Sub(loadedAt) < c.ttl
}

// GetCatalog 返回不可变目录快照（models + routes + providers + protocolBindings）。
func (c *GatewayConfigCache) GetCatalog(ctx context.Context) (*catalogSnapshot, error) {
	return c.catalog.Get(ctx, c.now, c.ttl, 10*time.Second, func(loadCtx context.Context) (*catalogSnapshot, error) {
		models, err := c.store.ListModels(loadCtx, true)
		if err != nil {
			return nil, err
		}
		routes, err := c.store.ListUpstreamRoutes(loadCtx, "", true)
		if err != nil {
			return nil, err
		}
		providers, err := c.store.ListUpstreamProviders(loadCtx, true)
		if err != nil {
			return nil, err
		}
		return buildCatalogSnapshot(models, routes, providers), nil
	})
}

func parseBaseHost(rawURL string) string {
	parsed, err := url.Parse(rawURL)
	if err != nil || parsed.Host == "" {
		return rawURL
	}
	return parsed.Host
}

func buildCatalogSnapshot(
	models []store.PlatformModelRecord,
	routes []store.UpstreamRouteRecord,
	providers []store.UpstreamProviderRecord,
) *catalogSnapshot {
	modelMap := make(map[string]store.PlatformModelRecord, len(models))
	enabledModels := make([]store.PlatformModelRecord, 0, len(models))
	for _, m := range models {
		modelMap[m.ModelID] = m
		if m.Enabled {
			enabledModels = append(enabledModels, m)
		}
	}
	providerMap := make(map[string]cachedProvider, len(providers))
	for _, p := range providers {
		providerMap[p.ID] = cachedProvider{record: p, baseHost: parseBaseHost(p.BaseURL)}
	}
	routesByModel := make(map[string][]store.UpstreamRouteRecord)
	for _, r := range routes {
		routesByModel[r.ModelID] = append(routesByModel[r.ModelID], r)
	}
	// 预构建协议绑定视图，对齐 store.ModelProtocolBindings 语义（路由池优先于模型单绑定）。
	bindingsByModel := make(map[string][]store.ModelProtocolBinding, len(models))
	for _, m := range models {
		modelRoutes := routesByModel[m.ModelID]
		if len(modelRoutes) > 0 {
			list := make([]store.ModelProtocolBinding, 0, len(modelRoutes))
			for _, r := range modelRoutes {
				p := providerMap[r.ProviderID].record
				list = append(list, store.ModelProtocolBinding{
					ProviderID:       r.ProviderID,
					RouteEnabled:     r.Enabled,
					ProviderEnabled:  p.Enabled,
					Protocol:         p.Protocol,
					APIKeyCiphertext: p.APIKeyCiphertext,
				})
			}
			bindingsByModel[m.ModelID] = list
			continue
		}
		if m.UpstreamProviderID != "" {
			if p, ok := providerMap[m.UpstreamProviderID]; ok {
				bindingsByModel[m.ModelID] = []store.ModelProtocolBinding{{
					ProviderID:       m.UpstreamProviderID,
					RouteEnabled:     true,
					ProviderEnabled:  p.record.Enabled,
					Protocol:         p.record.Protocol,
					APIKeyCiphertext: p.record.APIKeyCiphertext,
				}}
			}
		}
	}
	return &catalogSnapshot{
		models:          modelMap,
		enabledModels:   enabledModels,
		routesByModel:   routesByModel,
		providers:       providerMap,
		bindingsByModel: bindingsByModel,
	}
}

func (c *GatewayConfigCache) GetModel(ctx context.Context, modelID string) (*store.PlatformModelRecord, error) {
	snap, err := c.GetCatalog(ctx)
	if err != nil {
		return nil, err
	}
	model, ok := snap.models[modelID]
	if !ok {
		return nil, nil
	}
	copyModel := model
	return &copyModel, nil
}

func (c *GatewayConfigCache) ListEnabledModels(ctx context.Context) ([]store.PlatformModelRecord, *catalogSnapshot, error) {
	snap, err := c.GetCatalog(ctx)
	if err != nil {
		return nil, nil, err
	}
	out := make([]store.PlatformModelRecord, len(snap.enabledModels))
	copy(out, snap.enabledModels)
	return out, snap, nil
}

func (c *GatewayConfigCache) GetModelPricing(ctx context.Context) (*pricingSnapshotCache, error) {
	return c.pricing.Get(ctx, c.now, c.ttl, 10*time.Second, func(loadCtx context.Context) (*pricingSnapshotCache, error) {
		doc, err := c.store.GetModelPricing(loadCtx)
		if err != nil {
			return nil, err
		}
		var byModel map[string]*store.PricingEntry
		if doc != nil {
			byModel = make(map[string]*store.PricingEntry, len(doc.Entries))
			for i := range doc.Entries {
				if _, exists := byModel[doc.Entries[i].ModelID]; !exists {
					byModel[doc.Entries[i].ModelID] = &doc.Entries[i]
				}
			}
		}
		return &pricingSnapshotCache{doc: doc, byModel: byModel}, nil
	})
}

func (c *GatewayConfigCache) GetTeamPolicy(ctx context.Context, teamID string) (*store.TeamPolicyRecord, error) {
	for {
		c.policyMu.RLock()
		entry, ok := c.policies[teamID]
		c.policyMu.RUnlock()
		if ok && c.fresh(entry.loadedAt) {
			return entry.policy, nil
		}
		val, err, _ := c.policySF.Do(teamID, func() (any, error) {
			c.policyMu.RLock()
			epoch := c.policyEpoch.Load()
			cached, hit := c.policies[teamID]
			c.policyMu.RUnlock()
			if hit && c.fresh(cached.loadedAt) {
				return cached, nil
			}
			loadCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			policy, err := c.store.GetTeamPolicy(loadCtx, teamID)
			if err != nil {
				return nil, err
			}
			loaded := cachedTeamPolicy{loadedAt: c.now(), epoch: epoch, policy: policy}
			c.policyMu.Lock()
			defer c.policyMu.Unlock()
			// 加载期间如果团队策略被更新，旧快照既不能写回也不能返回给等待者。
			if c.policyEpoch.Load() == epoch {
				if len(c.policies) >= maxCachedTeamPolicies {
					clear(c.policies)
				}
				c.policies[teamID] = loaded
			}
			return loaded, nil
		})
		if err != nil {
			return nil, err
		}
		entry = val.(cachedTeamPolicy)
		if entry.epoch == c.policyEpoch.Load() {
			return entry.policy, nil
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
}

func (c *GatewayConfigCache) GetWebtools(ctx context.Context, load func(context.Context) (webtools.Snapshot, error)) (webtools.Snapshot, error) {
	cached, err := c.webtools.Get(ctx, c.now, c.ttl, 10*time.Second, func(loadCtx context.Context) (webtoolsSnapshotCache, error) {
		snapshot, err := load(loadCtx)
		if err != nil && !isAuthoritativeWebtoolsError(err) {
			// 瞬态数据库错误不缓存。
			return webtoolsSnapshotCache{}, err
		}
		return webtoolsSnapshotCache{snapshot: snapshot, err: err}, nil
	})
	if err != nil {
		return webtools.Snapshot{}, err
	}
	return cached.snapshot, cached.err
}

func isAuthoritativeWebtoolsError(err error) bool {
	return err == webtools.ErrUnavailable || err == webtools.ErrInvalid
}

// ShouldTouchDevice 结合设备最近活跃时间与进程内 60s 去重窗口，避免并发请求重复发 TouchDeviceToken SQL。
func (c *GatewayConfigCache) ShouldTouchDevice(deviceID string, lastUsedAt *time.Time, now time.Time) bool {
	if lastUsedAt != nil && now.Sub(*lastUsedAt) < deviceTouchThrottleWindow {
		return false
	}
	if c == nil {
		return true
	}
	c.touchMu.Lock()
	defer c.touchMu.Unlock()
	if prev, ok := c.deviceTouched[deviceID]; ok && now.Sub(prev) < deviceTouchThrottleWindow {
		return false
	}
	if len(c.deviceTouched) >= maxTrackedTouchDevices {
		for id, at := range c.deviceTouched {
			if now.Sub(at) >= deviceTouchThrottleWindow {
				delete(c.deviceTouched, id)
			}
		}
		if len(c.deviceTouched) >= maxTrackedTouchDevices {
			clear(c.deviceTouched)
		}
	}
	c.deviceTouched[deviceID] = now
	return true
}

func (deps Deps) notifyProvidersChanged() {
	if deps.ConfigCache != nil {
		deps.ConfigCache.InvalidateCatalog()
		deps.ConfigCache.InvalidateWebtools()
	}
	if deps.ConfigEvents != nil {
		deps.ConfigEvents.Emit(events.DomainProviders)
	}
}

func (deps Deps) getModel(ctx context.Context, modelID string) (*store.PlatformModelRecord, error) {
	if deps.ConfigCache != nil {
		return deps.ConfigCache.GetModel(ctx, modelID)
	}
	return deps.Store.GetModel(ctx, modelID)
}

func (deps Deps) getTeamPolicy(ctx context.Context, teamID string) (*store.TeamPolicyRecord, error) {
	if deps.ConfigCache != nil {
		return deps.ConfigCache.GetTeamPolicy(ctx, teamID)
	}
	return deps.Store.GetTeamPolicy(ctx, teamID)
}

func (deps Deps) shouldTouchDevice(deviceID string, lastUsedAt *time.Time, now time.Time) bool {
	if deviceID == "" {
		return false
	}
	if deps.ConfigCache != nil {
		return deps.ConfigCache.ShouldTouchDevice(deviceID, lastUsedAt, now)
	}
	return lastUsedAt == nil || now.Sub(*lastUsedAt) >= deviceTouchThrottleWindow
}

// canonicalProviderBaseHost 优先使用缓存预解析的 host，避免每次 attempt 重复 url.Parse。
func canonicalProviderBaseHost(target upstreamTarget) string {
	if target.BaseHost != "" {
		return target.BaseHost
	}
	return strings.TrimSpace(parseBaseHost(target.BaseURL))
}
