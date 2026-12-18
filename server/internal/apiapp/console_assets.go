package apiapp

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/vam12375/shucode-platform/server/internal/crypto"
	"github.com/vam12375/shucode-platform/server/internal/store"
)

const consoleAssetMaxInlineBytes = 2 << 20

var consoleAssetMimeTypes = map[string]string{
	".html":  "text/html; charset=utf-8",
	".js":    "text/javascript; charset=utf-8",
	".css":   "text/css; charset=utf-8",
	".svg":   "image/svg+xml",
	".png":   "image/png",
	".ico":   "image/x-icon",
	".woff2": "font/woff2",
}

type consoleAssetEntry struct {
	access       string
	isIndex      bool
	contentType  string
	cacheControl string
	etag         string
	modTime      time.Time
	size         int64
	body         []byte
}

type consoleAssetManifest struct {
	Version int               `json:"version"`
	Files   map[string]string `json:"files"`
}

func loadConsoleAssetCache(root *os.Root, manifest consoleAssetManifest) map[string]*consoleAssetEntry {
	cache := make(map[string]*consoleAssetEntry, len(manifest.Files)+1)
	loadOne := func(relative, access string, isIndex bool) {
		file, err := root.Open(relative)
		if err != nil {
			return
		}
		defer file.Close()
		info, err := file.Stat()
		if err != nil || !info.Mode().IsRegular() {
			return
		}
		var body []byte
		var sum [32]byte
		if info.Size() <= consoleAssetMaxInlineBytes {
			data, err := io.ReadAll(file)
			if err != nil {
				return
			}
			body = data
			sum = sha256.Sum256(data)
		} else {
			h := sha256.New()
			if _, err := io.Copy(h, file); err != nil {
				return
			}
			copy(sum[:], h.Sum(nil))
		}
		cacheControl := ""
		if access == "public" && !isIndex {
			cacheControl = "public, max-age=3600"
			if strings.HasPrefix(relative, "assets/") {
				cacheControl = "public, max-age=31536000, immutable"
			}
		}
		cache[relative] = &consoleAssetEntry{
			access:       access,
			isIndex:      isIndex,
			contentType:  consoleAssetMimeTypes[strings.ToLower(filepath.Ext(relative))],
			cacheControl: cacheControl,
			etag:         `"` + hex.EncodeToString(sum[:16]) + `"`,
			modTime:      info.ModTime().UTC(),
			size:         info.Size(),
			body:         body,
		}
	}
	loadOne("index.html", "public", true)
	for name, access := range manifest.Files {
		loadOne(name, access, false)
	}
	return cache
}

func consoleStaticMiddleware(deps *Deps) gin.HandlerFunc {
	rootPath, err := filepath.Abs(deps.Env.ConsoleDistDir)
	if err != nil {
		rootPath = deps.Env.ConsoleDistDir
	}
	manifest := readConsoleAssetManifest(rootPath)
	var staticRoot *os.Root
	var assets map[string]*consoleAssetEntry
	if manifest.Version != 1 {
		deps.Logger.Error("控制台资源清单无效，已停止交付静态资源")
	} else if r, openErr := os.OpenRoot(rootPath); openErr == nil {
		// 启动期打开一次 os.Root 并预加载文件元数据、内容哈希 ETag 与热路径小文件字节，
		// 消除每次请求的 os.OpenRoot、mime map 分配与磁盘重复读取。
		staticRoot = r
		assets = loadConsoleAssetCache(staticRoot, manifest)
	}
	return func(c *gin.Context) {
		requestPath := c.Request.URL.Path
		if (requestPath == "/" || requestPath == "/console") && (c.Request.Method == "GET" || c.Request.Method == "HEAD") {
			c.Redirect(http.StatusFound, "/console/")
			c.Abort()
			return
		}
		if !strings.HasPrefix(requestPath, "/console/") || strings.HasPrefix(requestPath, "/console/api/") {
			c.Next()
			return
		}
		c.Header("Cache-Control", "no-store")
		c.Header("X-Robots-Tag", "noindex, nofollow, noarchive")
		c.Abort()
		reject := func() { c.Status(http.StatusNotFound) }
		if manifest.Version != 1 || staticRoot == nil || (c.Request.Method != "GET" && c.Request.Method != "HEAD") {
			reject()
			return
		}
		relative := strings.TrimPrefix(requestPath, "/console/")
		if strings.ContainsAny(relative, "\\\x00") || strings.Contains(relative, "..") || strings.HasPrefix(relative, ".") || (relative != "" && path.Clean(relative) != relative) {
			reject()
			return
		}
		access, exists := manifest.Files[relative]
		isIndex := relative == "" || relative == "index.html"
		// 只有无扩展名的页面路径可回落；缺失资源、源映射、目录和清单一律 404。
		if !exists && !isIndex && path.Ext(relative) == "" && relative != "api" && relative != "assets" && !strings.HasPrefix(relative, "assets/") {
			isIndex = true
		}
		if isIndex {
			relative, access = "index.html", "public"
		} else if !exists || !allowConsoleAsset(c, deps, access) {
			reject()
			return
		}
		// 通过启动期持有的 os.Root 验证目标仍是目录内常规文件，防止运行期符号链接越界。
		info, err := staticRoot.Stat(relative)
		if err != nil || !info.Mode().IsRegular() {
			reject()
			return
		}
		entry := assets[relative]
		contentType := consoleAssetMimeTypes[strings.ToLower(filepath.Ext(relative))]
		if entry != nil && entry.contentType != "" {
			contentType = entry.contentType
		}
		c.Header("Content-Type", contentType)
		if access == "public" && !isIndex {
			if entry != nil && entry.cacheControl != "" {
				c.Header("Cache-Control", entry.cacheControl)
			} else {
				c.Header("Cache-Control", "public, max-age=3600")
				if strings.HasPrefix(relative, "assets/") {
					c.Header("Cache-Control", "public, max-age=31536000, immutable")
				}
			}
		}
		// 文件未发生磁盘变更且命中启动期缓存时，直接设置 ETag 并从只读内存表响应（支持 304 Not Modified）；
		// 私有资源在通过鉴权后依然维持 Cache-Control: private, no-store 且不暴露修改时间。
		if entry != nil && info.Size() == entry.size && info.ModTime().UTC().Equal(entry.modTime) {
			if entry.etag != "" {
				c.Header("ETag", entry.etag)
			}
			serveTime := time.Time{}
			if access == "public" {
				serveTime = entry.modTime
			}
			if entry.body != nil {
				http.ServeContent(c.Writer, c.Request, relative, serveTime, bytes.NewReader(entry.body))
				return
			}
			file, openErr := staticRoot.Open(relative)
			if openErr != nil {
				reject()
				return
			}
			defer file.Close()
			http.ServeContent(c.Writer, c.Request, relative, serveTime, file)
			return
		}
		file, err := staticRoot.Open(relative)
		if err != nil {
			reject()
			return
		}
		defer file.Close()
		serveTime := time.Time{}
		if access == "public" {
			serveTime = info.ModTime().UTC()
		}
		http.ServeContent(c.Writer, c.Request, relative, serveTime, file)
	}
}

// 原先整个 dist 可匿名读取，隐藏菜单无法阻止下载管理代码。
// 仅交付本次构建列出的文件；清单缺失、损坏、未知权限均拒绝，不能退回公开托管。
func readConsoleAssetManifest(root string) consoleAssetManifest {
	var manifest consoleAssetManifest
	data, err := os.ReadFile(filepath.Join(root, "asset-access.json"))
	if err != nil || json.Unmarshal(data, &manifest) != nil || manifest.Version != 1 {
		return consoleAssetManifest{}
	}
	for name, access := range manifest.Files {
		if !validConsoleAssetPath(name) || (access != "public" && access != "session" && access != "platform" && access != "setup") {
			return consoleAssetManifest{}
		}
	}
	return manifest
}

func validConsoleAssetPath(name string) bool {
	if name == "" || strings.ContainsAny(name, "\\\x00") || strings.HasPrefix(name, "/") {
		return false
	}
	for _, part := range strings.Split(name, "/") {
		if part == "" || strings.HasPrefix(part, ".") {
			return false
		}
	}
	switch strings.ToLower(filepath.Ext(name)) {
	case ".js", ".css", ".svg", ".png", ".ico", ".woff2":
		return true
	}
	return false
}

func allowConsoleAsset(c *gin.Context, deps *Deps, access string) bool {
	if access == "public" {
		return true
	}
	c.Header("Cache-Control", "private, no-store")
	c.Header("Vary", "Cookie")
	if access == "setup" {
		return setupAccessAllowed(c, deps, false)
	}
	if access != "session" && access != "platform" {
		return false
	}
	user, err := readSessionUser(c.Request.Context(), deps, c)
	if err != nil || user == nil {
		return false
	}
	if access == "platform" {
		return user.Role == store.RoleRoot && !rootMFAEnrollmentRequired(c.Request.Context(), deps, c, user)
	}
	return true
}

const setupAccessCookie = "mendao_setup_access"
const setupAccessTTL = 5 * time.Minute

type setupProof struct {
	Purpose string `json:"purpose"`
	Expires int64  `json:"expires"`
	Binding string `json:"binding"`
}

func setupCredentialBinding(deps *Deps) string {
	return crypto.HashToken("console-setup:" + deps.Env.BootstrapSecret)
}

// 短时加密凭据只用于初始化资源，不能代替账号会话；创建完成后立即失效。
func setupAccessAllowed(c *gin.Context, deps *Deps, allowHeader bool) bool {
	allowed := false
	if allowHeader {
		allowed = (deps.Env.MemoryDB && deps.Env.BootstrapSecret == "") ||
			(deps.Env.BootstrapSecret != "" && secretsEqual(c.GetHeader("x-bootstrap-secret"), deps.Env.BootstrapSecret))
	}
	if !allowed && deps.SecretBox != nil {
		var proof setupProof
		if value, err := deps.SecretBox.Decrypt(getCookieValue(c, setupAccessCookie)); err == nil && json.Unmarshal([]byte(value), &proof) == nil {
			allowed = proof.Purpose == "console-setup" && proof.Expires > deps.Now().Unix() &&
				proof.Expires <= deps.Now().Add(setupAccessTTL).Unix() && secretsEqual(proof.Binding, setupCredentialBinding(deps))
		}
	}
	if !allowed {
		return false
	}
	user, err := deps.Store.FindRootUser(c.Request.Context())
	return err == nil && user == nil
}

func registerSetupAccess(group *gin.RouterGroup, deps *Deps) {
	group.POST("/setup/access", func(c *gin.Context) {
		if !allowPublicRead(c, deps, "setup-access") {
			return
		}
		if !setupAccessAllowed(c, deps, true) || deps.SecretBox == nil {
			c.Status(http.StatusNotFound)
			return
		}
		payload, _ := json.Marshal(setupProof{Purpose: "console-setup", Expires: deps.Now().Add(setupAccessTTL).Unix(), Binding: setupCredentialBinding(deps)})
		value, err := deps.SecretBox.Encrypt(string(payload))
		if err != nil {
			internalError(c, deps, err)
			return
		}
		c.SetSameSite(http.SameSiteStrictMode)
		c.SetCookie(setupAccessCookie, value, int(setupAccessTTL.Seconds()), "/console", "", deps.Env.SecureCookies, true)
		c.JSON(200, okData(gin.H{}))
	})
}
