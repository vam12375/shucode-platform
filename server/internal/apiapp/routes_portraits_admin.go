package apiapp

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/vam12375/shucode-platform/server/internal/media"
	"github.com/vam12375/shucode-platform/server/internal/store"
)

func portraitAdminError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, media.ErrInvalid):
		c.JSON(400, fail(400, "请核对项目、密钥、直连渠道，以及每个团队的分组和模型权限。"))
	case errors.Is(err, media.ErrConflict):
		c.JSON(409, fail(409, "配置已变更，请重新加载后再保存。"))
	case errors.Is(err, media.ErrPortrait):
		c.JSON(503, fail(503, "无法读取方舟目录，请检查项目、只读权限和网络后重试。"))
	default:
		c.JSON(503, fail(503, "人像库配置不可用，请检查平台存储及加密设置。"))
	}
}
func portraitBody(c *gin.Context, dst any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, 512<<10))
	dec.DisallowUnknownFields()
	if dec.Decode(dst) != nil || dec.Decode(new(any)) != io.EOF {
		portraitAdminError(c, media.ErrInvalid)
		return false
	}
	return true
}
func portraitPageResult[T any](c *gin.Context, items []T) {
	page, _ := strconv.Atoi(c.Query("page"))
	const size = 24
	page = min(max(page, 1), max(1, (len(items)+size-1)/size))
	start := (page - 1) * size
	c.JSON(200, okData(gin.H{"items": items[start:min(start+size, len(items))], "total": len(items), "page": page, "pageSize": size}))
}
func registerPortraitAdmin(router *gin.Engine, deps *Deps) {
	group := router.Group("/console/api/media/portraits")
	handle := func(method, path string, fn func(*gin.Context, *media.PortraitLibrary, *store.UserRecord) error) {
		group.Handle(method, path, func(c *gin.Context) {
			c.Header("Cache-Control", "no-store")
			actor, ok := requireRoot(c.Request.Context(), deps, c)
			if !ok {
				return
			}
			l := deps.Media.Portraits
			if l == nil {
				portraitAdminError(c, media.ErrPortraitConfig)
				return
			}
			if err := fn(c, l, actor); err != nil {
				portraitAdminError(c, err)
			}
		})
	}
	handle("GET", "", func(c *gin.Context, l *media.PortraitLibrary, _ *store.UserRecord) error {
		settings, err := l.Settings(c.Request.Context())
		if err != nil {
			return err
		}
		c.JSON(200, okData(settings))
		return nil
	})
	handle("POST", "/test", func(c *gin.Context, l *media.PortraitLibrary, _ *store.UserRecord) error {
		var in media.PortraitDraft
		if !portraitBody(c, &in) {
			return nil
		}
		snap, err := l.Test(c.Request.Context(), in)
		if err != nil {
			return err
		}
		c.JSON(200, okData(gin.H{"groups": len(snap.Groups), "active": snap.Active, "total": snap.Total}))
		return nil
	})
	handle("PUT", "", func(c *gin.Context, l *media.PortraitLibrary, actor *store.UserRecord) error {
		var in media.PortraitDraft
		if !portraitBody(c, &in) {
			return nil
		}
		ctx := c.Request.Context()
		if err := l.Save(ctx, in); err != nil {
			return err
		}
		writeAudit(ctx, deps, actor, "media.portraits.update", "portrait_library", media.PortraitConfigKey, gin.H{"teams": len(in.Grants), "credentialsChanged": in.Access != ""})
		c.JSON(200, okData(gin.H{"saved": true}))
		return nil
	})
	handle("DELETE", "", func(c *gin.Context, l *media.PortraitLibrary, actor *store.UserRecord) error {
		var in struct {
			Version string `json:"version"`
		}
		if !portraitBody(c, &in) {
			return nil
		}
		if err := l.Disconnect(c.Request.Context(), in.Version); err != nil {
			return err
		}
		writeAudit(c.Request.Context(), deps, actor, "media.portraits.disconnect", "portrait_library", media.PortraitConfigKey, gin.H{})
		c.JSON(200, okData(gin.H{"saved": true}))
		return nil
	})
	handle("POST", "/sync", func(c *gin.Context, l *media.PortraitLibrary, _ *store.UserRecord) error {
		ctx := c.Request.Context()
		d, err := l.Current(ctx)
		if err != nil {
			return err
		}
		if err = d.Sync(ctx, true); err != nil {
			return err
		}
		if !l.IsCurrent(ctx, d) {
			return media.ErrConflict
		}
		c.JSON(200, okData(d.Snapshot()))
		return nil
	})
	handle("GET", "/catalog", func(c *gin.Context, l *media.PortraitLibrary, _ *store.UserRecord) error {
		ctx := c.Request.Context()
		d, err := l.Current(ctx)
		if err != nil {
			return err
		}
		if d != nil {
			if err = d.Sync(ctx, false); err != nil {
				return err
			}
			if !l.IsCurrent(ctx, d) {
				return media.ErrConflict
			}
		}
		items := []media.PortraitItem{}
		group, status, q := c.Query("groupId"), c.Query("status"), strings.ToLower(strings.TrimSpace(c.Query("q")))
		for _, v := range d.Snapshot().Items {
			if (group == "" || group == v.GroupID) && (status == "" || status == v.Status) && strings.Contains(strings.ToLower(v.Name+" "+v.Group), q) {
				items = append(items, v)
			}
		}
		portraitPageResult(c, items)
		return nil
	})
	handle("GET", "/usage", func(c *gin.Context, l *media.PortraitLibrary, _ *store.UserRecord) error {
		ctx := c.Request.Context()
		rows, err := deps.Store.ListPortraitUsage(ctx, c.Query("teamId"))
		if err != nil {
			return err
		}
		d, _ := l.Current(ctx)
		names := map[string]media.PortraitItem{}
		indexed := map[string]bool{}
		q := strings.ToLower(strings.TrimSpace(c.Query("q")))
		items := []store.PortraitUsage{}
		for _, v := range rows {
			if v.Name == "" && d != nil {
				if !indexed[v.TeamID] {
					for _, item := range d.Snapshot().Items {
						names[d.Key(v.TeamID, item)] = item
					}
					indexed[v.TeamID] = true
				}
				v.Name, v.Group = names[v.Key].Name, names[v.Key].Group
			}
			if strings.Contains(strings.ToLower(strings.Join([]string{v.Name, v.Group, v.ID, v.RequestID, v.Key}, " ")), q) {
				items = append(items, v)
			}
		}
		portraitPageResult(c, items)
		return nil
	})
}
