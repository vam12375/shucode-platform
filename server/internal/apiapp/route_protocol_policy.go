package apiapp

import (
	"context"
	"errors"

	"github.com/gin-gonic/gin"
	"github.com/vam12375/shucode-platform/server/internal/store"
)

var errModelRouteProtocolConflict = store.ErrUpstreamRouteProtocolConflict

func loadProvidersByID(ctx context.Context, deps *Deps) (map[string]store.UpstreamProviderRecord, error) {
	providers, err := deps.Store.ListUpstreamProviders(ctx, true)
	if err != nil {
		return nil, err
	}
	byID := make(map[string]store.UpstreamProviderRecord, len(providers))
	for _, p := range providers {
		byID[p.ID] = p
	}
	return byID, nil
}

func validateModelRouteProtocol(
	ctx context.Context,
	deps *Deps,
	modelID string,
	protocol store.UpstreamProtocol,
	excludeRouteID string,
) error {
	routes, err := deps.Store.ListUpstreamRoutes(ctx, modelID, true)
	if err != nil {
		return err
	}
	enabledRoutes := make([]store.UpstreamRouteRecord, 0, len(routes))
	for _, route := range routes {
		if route.Enabled && route.ID != excludeRouteID {
			enabledRoutes = append(enabledRoutes, route)
		}
	}
	if len(enabledRoutes) == 0 {
		return nil
	}
	// 一次批量拉取供应商替代循环内 N+1 GetUpstreamProvider。
	providers, err := loadProvidersByID(ctx, deps)
	if err != nil {
		return err
	}
	for _, route := range enabledRoutes {
		provider, exists := providers[route.ProviderID]
		if !exists {
			return errors.New("渠道路由引用了不存在的供应商")
		}
		if provider.Protocol != protocol {
			return errModelRouteProtocolConflict
		}
	}
	return nil
}

func validateProviderRouteProtocolMutation(
	ctx context.Context,
	deps *Deps,
	providerID string,
	protocol store.UpstreamProtocol,
) error {
	// 2 次批量查询（全部路由 + 全部供应商）替代原先 1 + M + M*R 嵌套 N+1。
	routes, err := deps.Store.ListUpstreamRoutes(ctx, "", true)
	if err != nil {
		return err
	}
	providers, err := loadProvidersByID(ctx, deps)
	if err != nil {
		return err
	}
	routesByModel := make(map[string][]store.UpstreamRouteRecord)
	for _, route := range routes {
		if route.Enabled {
			routesByModel[route.ModelID] = append(routesByModel[route.ModelID], route)
		}
	}
	for _, modelRoutes := range routesByModel {
		containsProvider := false
		var firstProtocol store.UpstreamProtocol
		conflict := false
		for _, route := range modelRoutes {
			upstream, exists := providers[route.ProviderID]
			if !exists {
				return errors.New("渠道路由引用了不存在的供应商")
			}
			candidateProtocol := upstream.Protocol
			if route.ProviderID == providerID {
				containsProvider = true
				candidateProtocol = protocol
			}
			if firstProtocol == "" {
				firstProtocol = candidateProtocol
			} else if candidateProtocol != firstProtocol {
				conflict = true
			}
		}
		if containsProvider && conflict {
			return errModelRouteProtocolConflict
		}
	}
	return nil
}

func findUpstreamRoute(ctx context.Context, deps *Deps, routeID string) (*store.UpstreamRouteRecord, error) {
	// 主键点查替代原先遍历全量模型逐个 ListUpstreamRoutes。
	return deps.Store.GetUpstreamRoute(ctx, routeID)
}

func writeRouteProtocolConflict(c *gin.Context, err error) bool {
	if !errors.Is(err, errModelRouteProtocolConflict) {
		return false
	}
	c.JSON(409, fail(409, errModelRouteProtocolConflict.Error()))
	return true
}
