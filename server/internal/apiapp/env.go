package apiapp

import (
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/vam12375/shucode-platform/server/internal/netutil"
	"github.com/vam12375/shucode-platform/server/internal/platformenv"
	"github.com/vam12375/shucode-platform/server/internal/turnstile"
)

// env.ts(控制面)的镜像:变量名/默认值/派生规则逐项一致。
type Env struct {
	Port            int
	Host            string
	DatabaseURL     string
	MemoryDB        bool
	PublicAPIOrigin string
	AppVersion      string
	AppSubject      string
	// PublicMediaCDNOrigin:签名媒体的对外 origin；空值回退 PublicAPIOrigin，兼容已有部署。
	PublicMediaCDNOrigin string
	PublicShareOrigin    string
	PublicAppOrigin      string
	PlatformSecretKey    string
	CookieDomain         string
	SecureCookies        bool
	GatewayAPIType       string // "openai-chat-completions" | "anthropic-messages"
	GatewayAPIBaseURL    string
	ReleaseBaseURL       string
	ConsoleDistDir       string
	PublicConsoleOrigin  string
	RedisURL             string
	AlertWebhookURL      string
	ReservationTTL       time.Duration
	// TrustedProxyIPs:只有 TCP 对端命中这些精确地址时才解析转发头。
	TrustedProxyIPs []string
	// BootstrapSecret:首次 root 初始化的一次性口令；生产模式未配置时拒绝初始化。
	BootstrapSecret string
	// AllowInsecureUpstreamURLs:仅本地开发/测试允许供应商地址使用 http。
	AllowInsecureUpstreamURLs bool
	// AllowPrivateUpstreamNetworks:允许出站访问私网/回环目标（自建内网上游）。
	AllowPrivateUpstreamNetworks bool
	// TrustCFConnectingIP:仅在可信代理就是 Cloudflare 边缘/cloudflared 且源站
	// 无法被直连时启用；否则优先使用经可信代理追加的 XFF。
	TrustCFConnectingIP bool
	// DeviceTokenTTL:设备凭据最长寿命；0 = 不按年龄过期（仍可吊销）。
	DeviceTokenTTL time.Duration
	// ConsoleAllowedHosts:非空时 /console 仅接受这些 Host（配合边缘 Access 按域名隔离管理面）。
	ConsoleAllowedHosts []string
	// SetupAllowedHosts:非空时首次初始化接口只在这些 Host 可达（建议专用初始化域名 + Access/VPN）。
	SetupAllowedHosts []string
	// HSTSMaxAgeSeconds:Strict-Transport-Security 的 max-age；0 表示不下发该头。
	// 只有配置了 https 公开地址时才生效（明文部署下发 HSTS 没有意义且有害）。
	HSTSMaxAgeSeconds int
	// HSTSIncludeSubdomains:是否覆盖子域。打开前该域下每个子域都必须提供有效 HTTPS，
	// 否则浏览器会把子域强制升级到 HTTPS 后撞证书错误且无法点击绕过（一年锁死）。
	HSTSIncludeSubdomains bool
	// HSTSPreload:仅用于 hstspreload.org 提交前的准备，提交后无法快速撤回。
	HSTSPreload bool
	// SecurityContact:security.txt 的上报渠道（mailto 或 https URL）。
	SecurityContact string
	// CSPReportURI:可选 CSP 违规上报地址；为空则不下发 report-uri/report-to。
	CSPReportURI string
	// RootMFARequired:可选加固；启用后 root 必须绑定 TOTP 才能进入业务接口。
	// 默认关闭；显式 ROOT_MFA_REQUIRED=true 才启用。
	RootMFARequired bool
	// SessionIdleTimeout:会话空闲超时；0 表示只按绝对过期时间判断。
	SessionIdleTimeout time.Duration
	// LoginMaxConcurrent:单实例同时执行口令 KDF 的登录请求上限。
	LoginMaxConcurrent int
	// TurnstileSiteKey/TurnstileSecretKey:登录页人机验证；两者必须同时配置。
	TurnstileSiteKey   string
	TurnstileSecretKey string
	TurnstileVerifyURL string
	// PendingSettlementDir:结算补偿 spool 目录（与网关共享卷时由 api 也能回灌）。
	PendingSettlementDir string
	// AuditOutboxDir:审计写入失败时的本地持久化队列。
	AuditOutboxDir string
	// 单机网关定时写入的统计快照；留空时不启用监控。
	GatewayStatsFile string
	// ReleaseManifestEnabled:桌面更新清单已接入真实安装包分发；未启用时禁止强制更新。
	ReleaseManifestEnabled bool
	SnapAnyAPIKey          string
	AlipayAppID            string
	AlipaySellerID         string
	AlipayPrivateKey       string
	AlipayPublicKey        string
	AlipayGateway          string
}

func LoadPlatformEnv() (*Env, error) {
	port, err := strconv.Atoi(platformenv.EnvOr("PORT", "8787"))
	if err != nil || port <= 0 || port > 65535 {
		return nil, fmt.Errorf("PORT 非法: %s", os.Getenv("PORT"))
	}
	memoryDB := platformenv.Truthy(os.Getenv("MEMORY_DB"))
	databaseURL := strings.TrimSpace(os.Getenv("DATABASE_URL"))
	if !memoryDB && databaseURL == "" {
		return nil, fmt.Errorf("必须提供 DATABASE_URL，或设置 MEMORY_DB=1 进入本地体验模式")
	}

	publicAPIOrigin, err := normalizeOrigin(platformenv.EnvOr("PUBLIC_API_ORIGIN", fmt.Sprintf("http://localhost:%d", port)))
	if err != nil {
		return nil, fmt.Errorf("PUBLIC_API_ORIGIN 非法: %v", err)
	}
	publicMediaCDNOrigin := strings.TrimSpace(os.Getenv("PUBLIC_MEDIA_CDN_ORIGIN"))
	if publicMediaCDNOrigin == "" {
		publicMediaCDNOrigin = publicAPIOrigin
	} else {
		publicMediaCDNOrigin, err = normalizeOrigin(publicMediaCDNOrigin)
		if err != nil {
			return nil, fmt.Errorf("PUBLIC_MEDIA_CDN_ORIGIN 非法: %v", err)
		}
		parsed, _ := url.Parse(publicMediaCDNOrigin)
		if parsed.Scheme == "http" {
			// Host 下载只接受 HTTPS 或明确本机 HTTP；启动时拒绝不兼容地址，避免生成不可下载的媒体 URL。
			switch strings.ToLower(parsed.Hostname()) {
			case "localhost", "127.0.0.1", "::1":
			default:
				return nil, fmt.Errorf("PUBLIC_MEDIA_CDN_ORIGIN 必须使用 HTTPS，仅本机开发允许 HTTP")
			}
		}
	}
	publicAppOrigin, err := normalizeOrigin(platformenv.EnvOr("PUBLIC_APP_ORIGIN", publicAPIOrigin))
	if err != nil {
		return nil, fmt.Errorf("PUBLIC_APP_ORIGIN 非法: %v", err)
	}
	publicShareOrigin := strings.TrimSpace(os.Getenv("PUBLIC_SHARE_ORIGIN"))
	if publicShareOrigin == "" {
		api, _ := url.Parse(publicAPIOrigin)
		if api.Hostname() == "localhost" || api.Hostname() == "127.0.0.1" || api.Hostname() == "::1" {
			publicShareOrigin = "http://127.0.0.1:5173"
		}
	} else {
		publicShareOrigin, err = normalizeOrigin(publicShareOrigin)
		if err != nil {
			return nil, fmt.Errorf("PUBLIC_SHARE_ORIGIN 非法: %w", err)
		}
		share, _ := url.Parse(publicShareOrigin)
		if share.Scheme != "https" && share.Hostname() != "localhost" && share.Hostname() != "127.0.0.1" && share.Hostname() != "::1" {
			return nil, fmt.Errorf("PUBLIC_SHARE_ORIGIN 仅允许 HTTPS 或本机 HTTP")
		}
	}
	gatewayAPIBaseURL := strings.TrimRight(platformenv.EnvOr("GATEWAY_BASE_URL", "https://gw.mendao.chat"), "/")
	gatewayAPIType := "openai-chat-completions"
	if strings.TrimSpace(os.Getenv("GATEWAY_API_TYPE")) == "anthropic-messages" {
		gatewayAPIType = "anthropic-messages"
	}
	if gatewayAPIType == "openai-chat-completions" {
		gatewayAPIBaseURL += "/v1"
	}
	reservationTTLSeconds, err := strconv.Atoi(platformenv.EnvOr("GATEWAY_RESERVATION_TTL_SEC", "1800"))
	if err != nil || reservationTTLSeconds <= 0 {
		return nil, fmt.Errorf("GATEWAY_RESERVATION_TTL_SEC 非法")
	}
	trustedProxies, err := netutil.ParseTrustedProxyIPsNamed(
		os.Getenv("API_TRUSTED_PROXY_IPS"), "API_TRUSTED_PROXY_IPS")
	if err != nil {
		return nil, err
	}
	publicConsoleOrigin := strings.TrimSpace(os.Getenv("PUBLIC_CONSOLE_ORIGIN"))
	if publicConsoleOrigin != "" {
		publicConsoleOrigin, err = normalizeOrigin(publicConsoleOrigin)
		if err != nil {
			return nil, fmt.Errorf("PUBLIC_CONSOLE_ORIGIN 非法: %v", err)
		}
	}
	var consoleAllowedHosts []string
	for _, raw := range strings.Split(os.Getenv("CONSOLE_ALLOWED_HOSTS"), ",") {
		if host := strings.ToLower(strings.TrimSpace(raw)); host != "" {
			consoleAllowedHosts = append(consoleAllowedHosts, host)
		}
	}
	var setupAllowedHosts []string
	for _, raw := range strings.Split(os.Getenv("SETUP_ALLOWED_HOSTS"), ",") {
		if host := strings.ToLower(strings.TrimSpace(raw)); host != "" {
			setupAllowedHosts = append(setupAllowedHosts, host)
		}
	}
	hstsMaxAge, err := strconv.Atoi(platformenv.EnvOr("HSTS_MAX_AGE", "31536000"))
	if err != nil || hstsMaxAge < 0 {
		return nil, fmt.Errorf("HSTS_MAX_AGE 非法")
	}
	deviceTokenTTLDays, err := strconv.Atoi(platformenv.EnvOr("DEVICE_TOKEN_TTL_DAYS", "0"))
	if err != nil || deviceTokenTTLDays < 0 {
		return nil, fmt.Errorf("DEVICE_TOKEN_TTL_DAYS 非法")
	}
	// 只配置一半会造成“前端不渲染、后端强制校验”或相反的半启用状态，启动时直接拒绝。
	turnstileSiteKey := strings.TrimSpace(os.Getenv("TURNSTILE_SITE_KEY"))
	turnstileSecretKey := strings.TrimSpace(os.Getenv("TURNSTILE_SECRET_KEY"))
	if (turnstileSiteKey == "") != (turnstileSecretKey == "") {
		return nil, fmt.Errorf("TURNSTILE_SITE_KEY 与 TURNSTILE_SECRET_KEY 必须同时配置")
	}
	// root 强制 MFA 是可选加固；默认关闭，显式设置 ROOT_MFA_REQUIRED=true 才启用。
	rootMFARequired := false
	if raw := strings.TrimSpace(os.Getenv("ROOT_MFA_REQUIRED")); raw != "" {
		rootMFARequired = platformenv.Truthy(raw)
	}
	sessionIdleMinutes, err := strconv.Atoi(platformenv.EnvOr("SESSION_IDLE_MINUTES", "30"))
	if err != nil || sessionIdleMinutes < 0 || sessionIdleMinutes > 10080 {
		return nil, fmt.Errorf("SESSION_IDLE_MINUTES 非法（0-10080）")
	}
	loginMaxConcurrent, err := strconv.Atoi(platformenv.EnvOr("LOGIN_MAX_CONCURRENT", "8"))
	if err != nil || loginMaxConcurrent < 1 || loginMaxConcurrent > 1024 {
		return nil, fmt.Errorf("LOGIN_MAX_CONCURRENT 非法（1-1024）")
	}
	cspReportURI := strings.TrimSpace(os.Getenv("CSP_REPORT_URI"))
	if cspReportURI != "" {
		parsed, parseErr := url.Parse(cspReportURI)
		if parseErr != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") ||
			parsed.Host == "" || parsed.User != nil ||
			strings.ContainsAny(cspReportURI, " \t\r\n\"'\\;,") {
			return nil, fmt.Errorf("CSP_REPORT_URI 必须是 http/https 绝对地址")
		}
	}
	return &Env{
		Port:                 port,
		Host:                 platformenv.EnvOr("HOST", "0.0.0.0"),
		DatabaseURL:          databaseURL,
		MemoryDB:             memoryDB,
		PublicAPIOrigin:      publicAPIOrigin,
		AppVersion:           strings.TrimSpace(os.Getenv("APP_VERSION")),
		AppSubject:           strings.TrimSpace(os.Getenv("APP_SUBJECT")),
		PublicMediaCDNOrigin: publicMediaCDNOrigin,
		PublicAppOrigin:      publicAppOrigin,
		PublicShareOrigin:    publicShareOrigin,
		PlatformSecretKey:    strings.TrimSpace(os.Getenv("PLATFORM_SECRET_KEY")),
		CookieDomain:         strings.TrimSpace(os.Getenv("COOKIE_DOMAIN")),
		SecureCookies:        strings.HasPrefix(publicAPIOrigin, "https:"),
		GatewayAPIType:       gatewayAPIType,
		GatewayAPIBaseURL:    gatewayAPIBaseURL,
		ReleaseBaseURL:       strings.TrimRight(platformenv.EnvOr("RELEASE_BASE_URL", publicAPIOrigin), "/"),
		ConsoleDistDir:       strings.TrimSpace(os.Getenv("CONSOLE_DIST_DIR")),
		PublicConsoleOrigin:  publicConsoleOrigin,
		RedisURL:             strings.TrimSpace(os.Getenv("REDIS_URL")),
		AlertWebhookURL:      strings.TrimSpace(os.Getenv("ALERT_WEBHOOK_URL")),
		ReservationTTL:       time.Duration(reservationTTLSeconds) * time.Second,
		TrustedProxyIPs:      trustedProxies,
		BootstrapSecret:      strings.TrimSpace(os.Getenv("BOOTSTRAP_SECRET")),
		AllowInsecureUpstreamURLs: platformenv.Truthy(
			os.Getenv("ALLOW_INSECURE_UPSTREAM_URLS")),
		AllowPrivateUpstreamNetworks: platformenv.Truthy(
			os.Getenv("UPSTREAM_ALLOW_PRIVATE_NETWORKS")),
		TrustCFConnectingIP:    platformenv.Truthy(os.Getenv("TRUST_CF_CONNECTING_IP")),
		ConsoleAllowedHosts:    consoleAllowedHosts,
		SetupAllowedHosts:      setupAllowedHosts,
		DeviceTokenTTL:         time.Duration(deviceTokenTTLDays) * 24 * time.Hour,
		HSTSMaxAgeSeconds:      hstsMaxAge,
		HSTSIncludeSubdomains:  platformenv.Truthy(os.Getenv("HSTS_INCLUDE_SUBDOMAINS")),
		HSTSPreload:            platformenv.Truthy(os.Getenv("HSTS_PRELOAD")),
		SecurityContact:        strings.TrimSpace(os.Getenv("SECURITY_CONTACT")),
		CSPReportURI:           cspReportURI,
		RootMFARequired:        rootMFARequired,
		SessionIdleTimeout:     time.Duration(sessionIdleMinutes) * time.Minute,
		LoginMaxConcurrent:     loginMaxConcurrent,
		TurnstileSiteKey:       turnstileSiteKey,
		TurnstileSecretKey:     turnstileSecretKey,
		TurnstileVerifyURL:     platformenv.EnvOr("TURNSTILE_VERIFY_URL", turnstile.DefaultEndpoint),
		PendingSettlementDir:   platformenv.EnvOr("PENDING_SETTLEMENT_DIR", "./data/pending-settlements"),
		AuditOutboxDir:         platformenv.EnvOr("AUDIT_OUTBOX_DIR", "./data/audit-outbox"),
		GatewayStatsFile:       strings.TrimSpace(os.Getenv("GATEWAY_STATS_FILE")),
		ReleaseManifestEnabled: platformenv.Truthy(os.Getenv("RELEASE_MANIFEST_ENABLED")),
		SnapAnyAPIKey:          strings.TrimSpace(os.Getenv("SNAPANY_API_KEY")),
		AlipayAppID:            strings.TrimSpace(os.Getenv("ALIPAY_APP_ID")),
		AlipaySellerID:         strings.TrimSpace(os.Getenv("ALIPAY_SELLER_ID")),
		AlipayPrivateKey:       strings.TrimSpace(os.Getenv("ALIPAY_PRIVATE_KEY")),
		AlipayPublicKey:        strings.TrimSpace(os.Getenv("ALIPAY_PUBLIC_KEY")),
		AlipayGateway:          strings.TrimSpace(os.Getenv("ALIPAY_GATEWAY")),
	}, nil
}

// normalizeOrigin:等价 new URL(value).origin(scheme + host[:port],丢弃路径等)。
func normalizeOrigin(value string) (string, error) {
	parsed, err := url.Parse(value)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return "", fmt.Errorf("不是合法的绝对地址")
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return "", fmt.Errorf("只支持 http/https origin")
	}
	if parsed.User != nil {
		return "", fmt.Errorf("origin 不允许包含 userinfo")
	}
	return parsed.Scheme + "://" + parsed.Host, nil
}
