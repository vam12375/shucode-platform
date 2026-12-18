// 模型网关入口(镜像 apps/gateway/src/index.ts):
// 内存模式为「无共享数据库,仅本地冒烟(无可用凭据)」——与 TS 一致,不灌演示数据。
package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/vam12375/shucode-platform/server/internal/compensation"
	"github.com/vam12375/shucode-platform/server/internal/crypto"
	"github.com/vam12375/shucode-platform/server/internal/events"
	"github.com/vam12375/shucode-platform/server/internal/gwapp"
	"github.com/vam12375/shucode-platform/server/internal/netguard"
	"github.com/vam12375/shucode-platform/server/internal/platformenv"
	"github.com/vam12375/shucode-platform/server/internal/ratelimit"
	"github.com/vam12375/shucode-platform/server/internal/store"
)

func main() {
	platformenv.LoadEnvFilesUpwards(".")
	logger := platformenv.NewLogger("gateway")

	env, err := gwapp.LoadEnv()
	if err != nil {
		logger.Error("启动失败", "error", err)
		os.Exit(1)
	}
	if !env.MemoryDB && len(env.TrustedProxyIPs) == 0 {
		logger.Warn("GATEWAY_TRUSTED_PROXY_IPS 未配置：经 Nginx 回源时客户端 IP 可能折叠到 Docker 网桥 IP")
	}

	ctx, stopBackground := context.WithCancel(context.Background())
	defer stopBackground()
	var platformStore store.PlatformStore
	if env.MemoryDB {
		logger.Warn("MEMORY_DB 模式：无共享数据库，仅用于本地冒烟（无可用凭据）")
		mem, err := store.NewMemoryStore(ctx, store.MemoryOptions{})
		if err != nil {
			logger.Error("启动失败", "error", err)
			os.Exit(1)
		}
		platformStore = mem
	} else {
		pg, err := store.NewPostgres(ctx, env.DatabaseURL)
		if err != nil {
			logger.Error("启动失败", "error", err)
			os.Exit(1)
		}
		platformStore = pg
	}
	if env.UpstreamAPIKey == "" && env.DatabaseURL != "" {
		logger.Warn("未配置 UPSTREAM_API_KEY，未绑定供应商的请求转发到上游会返回 401")
	}

	var secretBox *crypto.SecretBox
	if env.PlatformSecretKey != "" {
		secretBox, err = crypto.NewSecretBox(env.PlatformSecretKey)
		if err != nil {
			logger.Error("启动失败", "error", err)
			os.Exit(1)
		}
	}

	// 未配置 Redis 时必须传入 nil 接口，带类型的空指针会让网关误走 Redis 限流分支。
	var redisClient redis.UniversalClient
	var configEvents events.Bus
	if env.RedisURL != "" {
		options, err := redis.ParseURL(env.RedisURL)
		if err != nil {
			logger.Error("启动失败", "error", err)
			os.Exit(1)
		}
		redisClient = redis.NewClient(options)
		logger.Info("已启用 Redis 共享限流")
		redisBus, busErr := events.NewRedis(ctx, redisClient)
		if busErr != nil {
			logger.Warn("Redis 配置事件总线连接失败，回退进程内事件总线（依赖缓存 TTL 兜底刷新）", "error", busErr)
			configEvents = events.NewInProc()
		} else {
			configEvents = redisBus
			logger.Info("已启用 Redis 配置事件总线与不可变快照缓存")
		}
	} else {
		configEvents = events.NewInProc()
	}

	rateLimiter := ratelimit.NewGatewayLimiter(redisClient)
	traffic := env.Traffic
	admission := gwapp.NewAdmission(rateLimiter, traffic.Limit, traffic.QueueLimit, traffic.Wait)
	var streams *gwapp.StreamMetrics
	if traffic.StatsFile != "" {
		streams = &gwapp.StreamMetrics{}
	}
	gwapp.StartTrafficMonitor(ctx, traffic, admission, streams, logger)
	configCache := gwapp.NewGatewayConfigCache(ctx, platformStore, env, secretBox, configEvents, 30*time.Second, time.Now)

	settlementCompensator := compensation.NewSettlementCompensator(
		platformStore, env.PendingSettlementDir, logger, time.Now)

	deps := gwapp.Deps{
		Store:              platformStore,
		Env:                env,
		Now:                time.Now,
		Logger:             logger,
		SecretBox:          secretBox,
		Trusted:            gwapp.NewTrustedProxies(env.TrustedProxyIPs),
		RateLimiter:        rateLimiter,
		Admission:          admission,
		StreamMetrics:      streams,
		ConfigEvents:       configEvents,
		ConfigCache:        configCache,
		SettlementFallback: settlementCompensator,
		AttemptRecorder:    platformStore,
		HTTPClient: &http.Client{
			Transport: netguard.NewTransport(env.AllowPrivateUpstreamNetworks),
			// TS fetch redirect:"error":上游重定向视为连接失败,不跟随。
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
				return errors.New("上游重定向被禁止")
			},
		},
	}
	engine := gwapp.New(deps)

	// 结算补偿与过期预留回收已统一归口至 api 进程执行：
	// gateway 仅保留 SettlementFallback.Persist 负责失败时落 pending_settlements/共享 spool，
	// 不再启动重复的 Reconcile/ExpireStaleReservations 后台轮询，消除跨进程重复扫表与锁竞争。
	gwapp.StartProviderProber(ctx, deps, env.ProviderProbeInterval)
	gwapp.StartBackgroundGenerationWorker(ctx, deps, 2*time.Second)

	addr := fmt.Sprintf("%s:%d", env.Host, env.Port)
	server := &http.Server{
		Addr:    addr,
		Handler: engine,
		// 流式响应不受 WriteTimeout 约束；客户端上传、请求头与空闲连接有明确上限。
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       gwapp.GatewayReadTimeout,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}
	go func() {
		logger.Info("Mendao 模型网关已启动",
			"listen", "http://"+addr,
			"upstream", env.UpstreamBaseURL,
			"memoryDb", env.MemoryDB)
		if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("监听失败", "error", err)
			os.Exit(1)
		}
	}()

	shutdown := make(chan os.Signal, 2)
	signal.Notify(shutdown, syscall.SIGINT, syscall.SIGTERM)
	sig := <-shutdown
	logger.Info("收到停止信号，正在退出", "signal", sig.String())
	admission.Close()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	_ = server.Shutdown(shutdownCtx)
	stopBackground()
	configCache.Close()
	if configEvents != nil {
		configEvents.Close()
	}
	rateLimiter.Close()
	if redisClient != nil {
		_ = redisClient.Close()
	}
	_ = platformStore.Dispose(shutdownCtx)
}
