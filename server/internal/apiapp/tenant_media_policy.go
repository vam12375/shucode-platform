package apiapp

import (
	"context"
	"slices"
	"strings"

	"github.com/gin-gonic/gin"
)

// 原团队白名单只读取文本目录，限制消费的团队无法勾选媒体。沿用客户端的随机别名，存储和准入继续使用原型号。
type tenantMediaOptions struct {
	options  []gin.H
	aliases  map[string]string
	internal map[string]string
}

func tenantMediaPolicy(ctx context.Context, deps *Deps, selected []string) (tenantMediaOptions, error) {
	var result tenantMediaOptions
	models, _, err := deps.Media.Repo.ModelCatalog(ctx)
	if err != nil {
		return result, err
	}
	audio, err := deps.Media.BatchAudio(ctx)
	if err != nil {
		return result, err
	}
	names := map[string]string{}
	ids := make([]string, 0, len(models)+1)
	for _, model := range models {
		if !model.IsEnabled() && !slices.Contains(selected, model.ID) {
			continue
		}
		prefix := "图片 · "
		if model.Kind == "video" {
			prefix = "视频 · "
		}
		name := prefix + publicMediaModelGroupName(model)
		if len(model.Resolutions) > 0 {
			name += " · " + strings.Join(model.Resolutions, " / ")
		}
		if !model.IsEnabled() {
			// 保留既有团队授权，待全局重新启用后仍可使用原型号。
			name += " · 已停用"
		}
		ids = append(ids, model.ID)
		names[model.ID] = name
	}
	if audio != nil {
		ids = append(ids, audio.ID)
		names[audio.ID] = "音频 · " + audio.Name
	}
	aliases, err := ensureMediaAliases(ctx, deps.Store, ids)
	if err != nil {
		return result, err
	}
	// 保留已选择的下线项，管理员可明确取消；不得以历史别名新增已下线项。
	for _, id := range selected {
		if aliases[id] != "" && names[id] == "" {
			ids = append(ids, id)
			names[id] = "已下线媒体 · " + aliases[id]
		}
	}
	result.aliases = aliases
	result.internal = map[string]string{}
	for _, id := range ids {
		alias := aliases[id]
		result.internal[alias] = id
		result.options = append(result.options, gin.H{"modelId": alias, "displayName": names[id]})
	}
	return result, nil
}

func (o tenantMediaOptions) publicIDs(ids []string) []string {
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if alias := o.aliases[id]; alias != "" {
			id = alias
		}
		out = append(out, id)
	}
	return out
}
