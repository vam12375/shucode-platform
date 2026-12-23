package store

import (
	"context"
	"errors"
	"time"
)

// 与 ports.ts 的 PlatformStore 一一对应的存储端口。
// api/gateway 只依赖本接口;PG 与内存实现由 conformance 测试夹紧同语义。
type PlatformStore interface {
	ConversationShareArtifactStore
	ConversationShareStore
	// ---- users ----
	FindUserByEmail(ctx context.Context, email string) (*UserRecord, error)
	FindUserByID(ctx context.Context, id string) (*UserRecord, error)
	// FindRootUser:返回唯一超级管理员；未初始化时为 nil。
	FindRootUser(ctx context.Context) (*UserRecord, error)
	CreateUser(ctx context.Context, input UserInput) (*UserRecord, error)
	ListUsers(ctx context.Context) ([]UserRecord, error)
	// UpdateUser:patch 语义与 TS 完全一致——未提供的字段保持原值;
	// HasDisabled=true 且 DisabledAt=nil 表示显式启用。
	UpdateUser(ctx context.Context, id string, patch UpdateUserPatch) (*UserRecord, error)

	// ---- sessions ----
	CreateSession(ctx context.Context, record SessionRecord) error
	FindSession(ctx context.Context, tokenHash string) (*SessionRecord, error)
	TouchSession(ctx context.Context, tokenHash string, at time.Time) error
	DeleteSession(ctx context.Context, tokenHash string) error
	DeleteSessionsForUser(ctx context.Context, userID string) error

	// ---- teams ----
	EnsurePersonalAccount(ctx context.Context, userID string) (*TeamRecord, error)
	GetPersonalAccount(ctx context.Context, userID string) (*TeamRecord, error)
	IsPersonalAccountTeam(ctx context.Context, teamID string) (bool, error)
	GetBillingMode(ctx context.Context, userID string) (string, error)
	SetBillingMode(ctx context.Context, userID, mode string) error
	CreateTeam(ctx context.Context, input CreateTeamInput) (*TeamRecord, error)
	GetTeam(ctx context.Context, id string) (*TeamRecord, error)
	ListTeams(ctx context.Context) ([]TeamWithUsage, error)
	UpdateTeam(ctx context.Context, id string, patch UpdateTeamPatch) (*TeamRecord, error)
	// UpdateTeamWithAccounting:团队更新 + 额度流水 + 审计同事务提交。
	// adjustmentAction 为空表示本次不改额度；audit 为 nil 表示调用方另行写入。
	UpdateTeamWithAccounting(ctx context.Context, id string, patch UpdateTeamPatch, adjustmentAction string, audit *InsertAuditLogInput) (*TeamRecord, error)
	ListMembers(ctx context.Context, teamID string) ([]TeamMemberView, error)
	GetTeamMember(ctx context.Context, teamID, userID string) (*TeamMemberView, error)
	// Team assets share one team-scoped quota. Commit checks idempotency before
	// atomically enforcing limitBytes; created=false means an identical upload already exists.
	CommitTeamAsset(ctx context.Context, teamID string, record TeamAssetRecord, limitBytes int64) (saved TeamAssetRecord, created bool, err error)
	CommitTeamAssetForActiveMember(ctx context.Context, teamID string, record TeamAssetRecord, limitBytes int64) (saved TeamAssetRecord, created bool, err error)
	IsTeamAssetDeleted(ctx context.Context, teamID, id string) (bool, error)
	GetTeamAsset(ctx context.Context, teamID, id string) (*TeamAssetRecord, error)
	QueryTeamAssets(ctx context.Context, teamID, actorID string, query TeamAssetQuery) (TeamAssetQueryPage, error)
	SetTeamAssetFavorite(ctx context.Context, teamID, actorID, assetID string, favorite bool) error
	SetTeamAssetTags(ctx context.Context, teamID, actorID, assetID string, tags []string) error
	// ListTeamAssetPage returns created_at/id DESC and total usage from one snapshot.
	ListTeamAssetPage(ctx context.Context, teamID string, beforeCreatedAt *time.Time, beforeID string, limit int) (TeamAssetPage, error)
	RequestTeamAssetDeletion(ctx context.Context, teamID, actorID, assetID, requestID string, at time.Time) (TeamAssetDeletionRecord, error)
	ListTeamAssetDeletionRequests(ctx context.Context, teamID, actorID string, beforeAt *time.Time, beforeID string) (TeamAssetDeletionPage, bool, error)
	ReviewTeamAssetDeletion(ctx context.Context, teamID, actorID, requestID, decision string, at time.Time) (TeamAssetDeletionRecord, error)
	WithdrawTeamAssetDeletion(ctx context.Context, teamID, actorID, requestID string, at time.Time) (TeamAssetDeletionRecord, error)
	MarkTeamAssetDeletionBlobCleaned(ctx context.Context, teamID, requestID string, at time.Time) error
	ListTeamAssetBlobCleanups(ctx context.Context, teamID string) ([]TeamAssetDeletionRecord, error)
	UpdateTeamMember(ctx context.Context, teamID, userID string, patch TeamMemberPatch) (*TeamMemberView, error)
	GetTeamPolicy(ctx context.Context, teamID string) (*TeamPolicyRecord, error)
	SaveTeamPolicy(ctx context.Context, record TeamPolicyRecord) (*TeamPolicyRecord, error)
	GetCanvasToolPolicy(ctx context.Context, teamID string) (*CanvasToolPolicyRecord, error)
	SaveCanvasToolPolicy(ctx context.Context, teamID string, expectedRevision int64, record CanvasToolPolicyRecord) (*CanvasToolPolicyRecord, error)
	CreateTeamInvitation(ctx context.Context, record TeamInvitationRecord) error
	FindTeamInvitationByHash(ctx context.Context, tokenHash string) (*TeamInvitationRecord, error)
	ListTeamInvitations(ctx context.Context, teamID string) ([]TeamInvitationRecord, error)
	RevokeTeamInvitation(ctx context.Context, teamID, id string, at time.Time) (bool, error)
	AcceptTeamInvitation(ctx context.Context, tokenHash, userID string, at time.Time) (*TeamInvitationRecord, error)
	AddMember(ctx context.Context, teamID, userID string, role TeamMemberRole) error
	RemoveMember(ctx context.Context, teamID, userID string) (bool, error)
	ListTeamsForUser(ctx context.Context, userID string) ([]TeamMembership, error)
	// ListAllMemberships:跨团队列出全部成员关系(展平含团队名)，按加入时间升序。
	// 供控制台账号列表一次性注入归属，避免按用户逐一查询。
	ListAllMemberships(ctx context.Context) ([]AllMembershipRow, error)

	// ---- payments: order, quota, ledger and audit share one transaction ----
	CreatePaymentOrder(ctx context.Context, record PaymentOrderRecord) (*PaymentOrderRecord, error)
	GetPaymentOrder(ctx context.Context, outTradeNo string) (*PaymentOrderRecord, error)
	ListPaymentOrders(ctx context.Context, filter PaymentOrderFilter) ([]PaymentOrderRecord, error)
	// 首次核对在付款期限到达时领取；显式重试时间或上一轮未完成的租约到期后可重新领取。
	ClaimDuePaymentReconciliation(ctx context.Context, at, leaseUntil time.Time) (*PaymentOrderRecord, error)
	// 只有持有当前租约且仍待确认的订单才能重排。后台调度不阻塞手动查询和支付通知。
	FinishPaymentReconciliation(ctx context.Context, outTradeNo string, leaseUntil, next time.Time) error
	ClaimPaymentSuccess(ctx context.Context, input PaymentSuccessInput) (order *PaymentOrderRecord, alreadyApplied bool, err error)
	ClosePaymentOrder(ctx context.Context, outTradeNo string, at time.Time) (*PaymentOrderRecord, error)
	GetPaymentPackageCatalog(ctx context.Context) (*PaymentPackageCatalog, error)
	SavePaymentPackageCatalog(ctx context.Context, expectedRevision string, catalog PaymentPackageCatalog) (*PaymentPackageCatalog, error)
	CreatePlanPaymentOrder(ctx context.Context, record PaymentOrderRecord, catalogRevision, sku string) (*PaymentOrderRecord, error)
	CreateBillingSessionBinding(ctx context.Context, input BillingSessionBindingInput) (*BillingSessionBinding, error)
	ResolveBillingSessionBinding(ctx context.Context, bindingID, userID, deviceTokenID string) (*BillingSessionBinding, error)

	// ---- manual quota requests ----
	CreateQuotaRequest(ctx context.Context, record QuotaRequestRecord) error
	ListQuotaRequests(ctx context.Context, teamID string) ([]QuotaRequestRecord, error)
	ListPendingQuotaRequests(ctx context.Context, limit int64) ([]QuotaRequestRecord, error)
	ReviewQuotaRequest(ctx context.Context, id, reviewerID, decision, note string, at time.Time) (*QuotaRequestRecord, error)

	// ---- device tokens ----
	CreateDeviceToken(ctx context.Context, record DeviceTokenRecord) error
	FindDeviceTokenByHash(ctx context.Context, tokenHash string) (*DeviceTokenRecord, error)
	FindDeviceTokenByID(ctx context.Context, id string) (*DeviceTokenRecord, error)
	ListDeviceTokens(ctx context.Context, userID string) ([]DeviceTokenRecord, error)
	ListDeviceTokensPage(ctx context.Context, filter DeviceTokenFilter) ([]DeviceTokenRecord, error)
	SummarizeDeviceTokens(ctx context.Context, filter DeviceTokenFilter, recentSince, dailySince time.Time, includeTeams, includeDaily bool) (*DeviceTokenSummary, error)
	TouchDeviceToken(ctx context.Context, id string, at time.Time) error
	RevokeDeviceToken(ctx context.Context, id string, at time.Time) error
	// 吊销用户全部设备凭据,返回本次新吊销条数;已吊销保持原 revoked_at。
	RevokeDeviceTokensForUser(ctx context.Context, userID string, at time.Time) (int64, error)

	// ---- personal API keys ----
	CreateAPIKey(ctx context.Context, record APIKeyRecord) error
	FindAPIKeyByHash(ctx context.Context, hash string) (*APIKeyRecord, error)
	FindAPIKeyForUser(ctx context.Context, userID, keyID string) (*APIKeyRecord, error)
	ListAPIKeys(ctx context.Context, userID string) ([]APIKeyUsage, error)
	RevokeAPIKey(ctx context.Context, userID, keyID string, at time.Time) (bool, error)
	UpdateAPIKeyLimits(ctx context.Context, userID, keyID string, limits APIKeyLimits) (bool, error)
	SumAPIKeyUsage(ctx context.Context, keyID string, now time.Time) (APIKeyUsageTotals, error)

	// ---- login flows ----
	CreateLoginFlow(ctx context.Context, record LoginFlowRecord) error
	GetLoginFlow(ctx context.Context, id string) (*LoginFlowRecord, error)
	UpdateLoginFlow(ctx context.Context, id string, patch UpdateLoginFlowPatch) (*LoginFlowRecord, error)
	// UpdateLoginFlowIfStatus:仅当前状态等于 expected 时应用 patch。
	// 授权/拒绝/过期都走条件更新，避免旧请求把 consumed 回写成 authorized。
	UpdateLoginFlowIfStatus(ctx context.Context, id string, expected LoginFlowStatus, patch UpdateLoginFlowPatch) (*LoginFlowRecord, error)
	// RevokeLoginFlowsForUser:密码重置/禁用/降级时作废该用户所有未消费登录流。
	// 只处理 pending/authorized，已消费/已拒绝/已过期保持原状。
	RevokeLoginFlowsForUser(ctx context.Context, userID string, at time.Time) (int64, error)
	// 条件消费:仅 status=authorized 时置 consumed 并返回——并发轮询只签发一次。
	ConsumeLoginFlow(ctx context.Context, id string, consumedAt time.Time) (*LoginFlowRecord, error)
	// DeleteExpiredLoginFlows:清理已过期的登录流，返回删除条数。
	DeleteExpiredLoginFlows(ctx context.Context, before time.Time) (int64, error)

	// ---- releases ----
	InsertRelease(ctx context.Context, input InsertReleaseInput) (*ReleaseRecord, error)
	ListReleases(ctx context.Context) ([]ReleaseRecord, error)
	GetRelease(ctx context.Context, revision int64) (*ReleaseRecord, error)
	GetActiveReleaseRevision(ctx context.Context) (*int64, error)
	GetActiveRelease(ctx context.Context) (*ReleaseRecord, error)
	ActivateRelease(ctx context.Context, revision int64) (*ReleaseRecord, error)
	GetMaxReleaseRevision(ctx context.Context) (*int64, error)

	// ---- models ----
	ListModels(ctx context.Context, includeDisabled bool) ([]PlatformModelRecord, error)
	GetModel(ctx context.Context, modelID string) (*PlatformModelRecord, error)
	CompareAndSwapModelDisplayName(ctx context.Context, modelID, expectedName, displayName string) (bool, error)
	UpsertModel(ctx context.Context, input UpsertModelInput) (*PlatformModelRecord, error)
	// SetModelConfig:只更新客户端能力配置；recommended 时清空 override。
	SetModelConfig(ctx context.Context, modelID, mode string, config []byte) (*PlatformModelRecord, error)
	DeleteModel(ctx context.Context, modelID string) (bool, error)

	// ---- upstream providers ----
	ListUpstreamProviders(ctx context.Context, includeDisabled bool) ([]UpstreamProviderRecord, error)
	GetUpstreamProvider(ctx context.Context, id string) (*UpstreamProviderRecord, error)
	CreateUpstreamProvider(ctx context.Context, input CreateUpstreamProviderInput) (*UpstreamProviderRecord, error)
	UpdateUpstreamProvider(ctx context.Context, id string, patch UpdateUpstreamProviderPatch) (*UpstreamProviderRecord, error)
	DeleteUpstreamProvider(ctx context.Context, id string) (bool, error)
	// 控制台测试结果原样落库(密钥不落)。
	RecordProviderTestResult(ctx context.Context, id string, result ProviderTestOutcome) error
	// 网关失败熔断:并发安全地 +1 计数,达到阈值(>0)原子转 auto 停用;
	// 只作用于 enabled 行,返回本次是否触发停用。
	ReportUpstreamFailure(ctx context.Context, id, reason string, threshold int64) (bool, error)
	ReportUpstreamSuccess(ctx context.Context, id string) error
	// RecoverUpstreamProvider:仅自动熔断的供应商可自动恢复；手动停用保持停用。
	RecoverUpstreamProvider(ctx context.Context, id string, at time.Time) (bool, error)

	// ---- upstream routes(渠道池) ----
	ModelProtocolBindings(ctx context.Context, modelIDs []string) (map[string][]ModelProtocolBinding, error)
	ListUpstreamRoutes(ctx context.Context, modelID string, includeDisabled bool) ([]UpstreamRouteRecord, error)
	GetUpstreamRoute(ctx context.Context, id string) (*UpstreamRouteRecord, error)
	CreateUpstreamRoute(ctx context.Context, input CreateUpstreamRouteInput) (*UpstreamRouteRecord, error)
	UpdateUpstreamRoute(ctx context.Context, id string, patch UpdateUpstreamRoutePatch) (*UpstreamRouteRecord, error)
	DeleteUpstreamRoute(ctx context.Context, id string) (bool, error)

	// ---- model pricing(内容版本乐观锁,KV 承载) ----
	GetModelPricing(ctx context.Context) (*PricingDocSnapshot, error)
	SaveModelPricing(ctx context.Context, entries []PricingEntry, expectedVersion string) (*PricingDocSnapshot, error)

	// ---- admin audit ----
	InsertAuditLog(ctx context.Context, entry InsertAuditLogInput) error
	ListAuditLogs(ctx context.Context, filter AuditLogFilter) ([]AdminAuditLogView, error)
	InsertQuotaAdjustment(ctx context.Context, entry InsertQuotaAdjustmentInput) error
	ListQuotaAdjustments(ctx context.Context, teamID string, limit int64) ([]TeamQuotaAdjustmentView, error)
	// ListCreditLedger:同一快照合并已结算消费与非零额度变化；用户过滤只作用于消费。
	ListCreditLedger(ctx context.Context, filter CreditLedgerFilter) (CreditLedgerPage, error)

	// ---- media normalized tables (media_projects / media_assets) ----
	GetMediaProject(ctx context.Context, teamID, projectID string) ([]byte, error)
	ListMediaProjects(ctx context.Context, teamID string) ([][]byte, error)
	ListPortraitUsage(ctx context.Context, teamID string) ([]PortraitUsage, error)
	CompareAndSwapMediaProject(ctx context.Context, teamID, projectID string, expected, value []byte) (bool, error)
	GetMediaAsset(ctx context.Context, teamID, assetID string) ([]byte, error)
	ListMediaAssets(ctx context.Context, teamID string, includeDeleted bool) ([][]byte, error)
	CountMediaAssets(ctx context.Context, teamID string) (int, error)
	InsertMediaAssetIfAbsent(ctx context.Context, teamID, assetID string, payload []byte, maxCount int) (inserted bool, existing []byte, err error)
	CompareAndSwapMediaAsset(ctx context.Context, teamID, assetID string, expected, value []byte, maxCount int) (bool, error)
	DeleteActiveMediaAsset(ctx context.Context, teamID, assetID string) error
	FindMediaAssetByDeletionRequest(ctx context.Context, teamID, requestID string) (assetID string, payload []byte, err error)

	// ---- config kv ----
	GetConfigValue(ctx context.Context, key string) ([]byte, error)
	GetConfigValues(ctx context.Context, keys []string) (map[string][]byte, error)
	SetConfigValue(ctx context.Context, key string, value []byte) error
	ListDueMediaProjectChecks(ctx context.Context, now time.Time, perQueueLimit int) ([]MediaProjectCheck, error)
	ScheduleMediaProjectCheck(ctx context.Context, key string, generation int64, next time.Time) error
	CompareAndSwapConfigValue(ctx context.Context, key string, expected, value []byte) (bool, error)

	// ---- user preferences ----
	// AgentMediaPreferences are account-scoped and independent of team/provider config.
	GetAgentMediaPreferences(ctx context.Context, userID string) (*AgentMediaPreferencesRecord, error)
	SaveAgentMediaPreferences(ctx context.Context, userID string, expectedVersion *int64, preferences []byte, at time.Time) (*AgentMediaPreferencesRecord, error)

	// ---- usage ----
	InsertUsage(ctx context.Context, record UsageRecord) error
	ListUsage(ctx context.Context, filter UsageFilter) ([]UsageRecord, error)
	// ListUsageForExport:导出专用，允许超过列表默认 500 条上限。
	ListUsageForExport(ctx context.Context, filter UsageFilter, max int64) ([]UsageRecord, error)
	// ListUsageCSV 只投影导出字段，只有 root 导出时才读取上游路由与客户端 IP。
	ListUsageCSV(ctx context.Context, filter UsageFilter, max int64, includeRouting bool) ([]UsageCSVRow, error)
	// StreamUsageCSV 在同一快照中按 (created_at, id) 倒序分批导出，返回回调成功处理的行数。
	StreamUsageCSV(ctx context.Context, filter UsageFilter, max int64, includeRouting bool, batchSize int64, onBatch func(UsageCSVBatch) error) (int64, error)
	// ListUsageModels 只返回筛选范围内不同的历史模型键。
	ListUsageModels(ctx context.Context, filter UsageFilter) ([]string, error)
	AggregateUsage(ctx context.Context, filter UsageFilter) ([]UsageAggregateRow, error)
	// AggregateUsageCosts:按筛选范围汇总冻结成本快照，不读取当前价格回填历史。
	AggregateUsageCosts(ctx context.Context, filter UsageFilter) (*UsageCostSummary, error)
	// 时间桶按上海墙钟(UTC+8)切分;空桶不返回,按桶起点升序。
	// 无维度过滤时优先读小时 rollup，带维度过滤时回退明细。
	AggregateUsageSeries(ctx context.Context, filter UsageFilter, granularity UsageSeriesGranularity) ([]UsageSeriesRow, error)
	// groupIDs 为 nil 时不额外筛选，空切片不匹配任何组。total 仅用于单团队成员排行。
	AggregateUsageSeriesByGroup(ctx context.Context, filter UsageFilter, granularity UsageSeriesGranularity, dimension UsageSeriesGroupDimension, groupIDs []string) ([]UsageSeriesGroupRow, error)

	// ---- quota(Gateway 临界区) ----
	// 原子检查已结算余额/预算并登记请求身份；准入不预留金额，结算按实际费用完整入账。
	AdmitUsage(ctx context.Context, input ReserveQuotaInput) (ReserveResult, error)
	// 原子「检查 + 预留 + 幂等占位」:request_id 重复返回 duplicate。
	// 仅供兼容历史与测试，新计费入口使用 AdmitUsage。
	ReserveQuota(ctx context.Context, input ReserveQuotaInput) (ReserveResult, error)
	GetQuotaReservation(ctx context.Context, id string) (*QuotaReservationRecord, error)
	// SettleReservation:同事务完成预留状态、团队额度与 usage 落库；重复结算幂等。
	SettleReservation(ctx context.Context, reservationID string, record UsageRecord) error
	// ReleaseReservationByID:仅 reserved 状态可释放，释放团队预留。
	ReleaseReservationByID(ctx context.Context, reservationID string, at time.Time) error
	// ExpireStaleReservations:回收过期预留，返回本次回收条数。
	ExpireStaleReservations(ctx context.Context, before time.Time) (int64, error)
	ListOpenReservations(ctx context.Context, limit int64) ([]QuotaReservationRecord, error)
	CreateBackgroundGeneration(ctx context.Context, job BackgroundGenerationJob) error
	// 只保存合法累计用量观察值，不结算；旧观察不能覆盖新值，返回权威任务快照。
	UpdateBackgroundGenerationUsage(ctx context.Context, reservationID string, record UsageRecord) (*BackgroundGenerationJob, error)
	FindBackgroundGeneration(ctx context.Context, teamID, responseID string) (*BackgroundGenerationJob, error)
	ClaimBackgroundGenerations(ctx context.Context, now, leaseUntil time.Time, limit int64) ([]BackgroundGenerationJob, error)
	HoldBackgroundGenerationForReview(ctx context.Context, reservationID string) error
	RetryBackgroundGeneration(ctx context.Context, reservationID string, nextPollAt time.Time, lastError string) error
	// FinishBackgroundGeneration 首个终态在同一事务内完成额度实扣、结果留存与核对项关闭。
	FinishBackgroundGeneration(ctx context.Context, reservationID string, record UsageRecord, response []byte, status int, contentType string, at time.Time) error
	DeleteBackgroundGeneration(ctx context.Context, reservationID string) error

	// ---- 结算失败补偿 ----
	// EnqueuePendingSettlement:结算重试耗尽后持久化整条 usage；同一预留幂等。
	EnqueuePendingSettlement(ctx context.Context, reservationID string, record UsageRecord) error
	// ListPendingSettlements:按状态/到期时间列出补偿任务（worker 用 pending+due）。
	ListPendingSettlements(ctx context.Context, filter PendingSettlementFilter) ([]PendingSettlementRecord, error)
	// ApplyPendingSettlement 在同一事务内校验 pending/attempts，完成实扣和补偿状态更新。
	ApplyPendingSettlement(ctx context.Context, item PendingSettlementRecord) error
	// RecordPendingSettlementFailure 只接受对应尝试的结果，retryAt 为空时转人工核对。
	RecordPendingSettlementFailure(ctx context.Context, reservationID string, expectedAttempts, attempts int64, reason string, retryAt *time.Time) (bool, error)
	CountPendingSettlements(ctx context.Context, status PendingSettlementStatus) (int64, error)
	// InsertGatewayAttempt:追加一次上游尝试轨迹（供应商请求 ID/状态码/最终 outcome）。
	InsertGatewayAttempt(ctx context.Context, record GatewayAttemptRecord) error

	// ---- ops / alerts ----
	OpsOverview(ctx context.Context, since time.Time) (*OpsOverview, error)
	OpsSeries(ctx context.Context, since time.Time, bucketMinutes int64) ([]OpsSeriesPoint, error)
	// AggregateModelStatus:模型状态被动监控，按 (模型[, 渠道], UTC 时间桶) 聚合真实请求的成败与延迟分位；
	// 空桶不返回，'aborted' 与非渠道原因的错误类型不计入分母，口径见 model_status.go。
	AggregateModelStatus(ctx context.Context, filter ModelStatusFilter) ([]ModelStatusBucket, error)
	ListAlertRules(ctx context.Context) ([]AlertRuleRecord, error)
	UpsertAlertRule(ctx context.Context, input UpsertAlertRuleInput) (*AlertRuleRecord, error)
	DeleteAlertRule(ctx context.Context, id string) (bool, error)
	OpenAlertEventForRule(ctx context.Context, ruleID string) (*AlertEventRecord, error)
	InsertAlertEvent(ctx context.Context, rule AlertRuleRecord, value, message string, at time.Time) (*AlertEventRecord, error)
	ResolveAlertEvent(ctx context.Context, id string, at time.Time) (bool, error)
	ResolveOpenAlertEventsForRule(ctx context.Context, ruleID string, at time.Time) (int64, error)
	ListAlertEvents(ctx context.Context, status string, limit int64) ([]AlertEventRecord, error)

	// ---- legacy quota helpers(旧调用方/测试保留) ----
	// 原子「检查 + 预留」:disabled_at 为空且(unlimited 或配额足够)时加入预留。
	TryReserveQuota(ctx context.Context, teamID string, micro int64) (bool, error)
	// 结算与账本写入必须同事务:预留转实扣 + usage 落库。
	SettleUsage(ctx context.Context, record UsageRecord, reservedMicro int64) error
	ReleaseReservation(ctx context.Context, teamID string, micro int64) error

	Dispose(ctx context.Context) error
}

// TeamMembership:listTeamsForUser 的返回行。
type TeamMembership struct {
	MemberDisabledAt     *time.Time
	MonthlyBudgetCredits string
	Team                 TeamRecord
	Role                 TeamMemberRole
}

// AllMembershipRow:ListAllMemberships 的展平行(成员关系 + 团队名，不含用户与团队全字段)。
type AllMembershipRow struct {
	TeamID               string
	TeamName             string
	UserID               string
	Role                 TeamMemberRole
	MonthlyBudgetCredits string
	MemberDisabledAt     *time.Time
	JoinedAt             time.Time
}

// ---- 语义错误(两实现都必须等价返回;路由层翻译为响应) ----

var (
	ErrUserAlreadyInTeam                = errors.New("用户已属于其他团队")
	ErrAmbiguousTeam                    = errors.New("用户存在多个有效团队，请先修正团队归属")
	ErrLastTeamAdmin                    = errors.New("不能移除、停用或降级最后一位团队管理员")
	ErrMediaAssetLimit                  = errors.New("asset_limit")
	ErrInvitationInvalid                = errors.New("邀请已失效、过期或被使用")
	ErrInvitationEmailMismatch          = errors.New("邀请邮箱与账号邮箱不匹配")
	ErrEmailTaken                       = errors.New("邮箱已存在")
	ErrTeamNameTaken                    = errors.New("团队名已存在")
	ErrReleaseTaken                     = errors.New("Release revision 已存在")
	ErrProviderNameTaken                = errors.New("供应商名已存在")
	ErrRootUserExists                   = errors.New("超级管理员已存在")
	ErrRootUserProtected                = errors.New("超级管理员不能被禁用或降级")
	ErrReservationNotFound              = errors.New("额度预留不存在")
	ErrCreditChargeCapped               = errors.New("实扣金额已按团队额度下限封顶")
	ErrInvalidCreditCharge              = errors.New("credit 金额非法或超出存储范围")
	ErrReservationMismatch              = errors.New("reservation owner mismatch")
	ErrPendingSettlementChanged         = errors.New("pending settlement already updated")
	ErrInvalidInput                     = errors.New("invalid store input")
	ErrDuplicate                        = errors.New("duplicate store input")
	ErrTeamAssetStorageLimit            = errors.New("team asset storage limit exceeded")
	ErrTeamAssetConflict                = errors.New("team asset id conflicts with an existing upload")
	ErrTeamAssetTeamNotFound            = errors.New("team asset team not found")
	ErrTeamAssetNotFound                = errors.New("team asset or deletion request not found")
	ErrTeamAssetForbidden               = errors.New("team asset operation forbidden")
	ErrPreferenceVersionConflict        = errors.New("user preference version conflict")
	ErrCanvasToolPolicyRevisionConflict = errors.New("canvas tool policy revision conflict")
	ErrTeamPolicyRevisionConflict       = errors.New("team policy revision conflict")
	ErrBillingModeInvalid               = errors.New("invalid billing mode")
	ErrPersonalAccountForbidden         = errors.New("personal billing account cannot be used as an organization")
	ErrPaymentPackageConflict           = errors.New("payment package order conflicts with existing parameters")
	ErrBillingBindingNotFound           = errors.New("billing session binding not found")
	ErrBillingBindingForbidden          = errors.New("billing session binding forbidden")
	ErrBillingBindingConflict           = errors.New("billing session binding conflicts with existing parameters")
)

// ResolveUserTeam 显式拒绝既存多团队歧义，避免按列表顺序错误扣费。
func ResolveUserTeam(ctx context.Context, st PlatformStore, userID string) (*TeamMembership, error) {
	memberships, err := st.ListTeamsForUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	var selected *TeamMembership
	for _, membership := range memberships {
		if membership.Team.DisabledAt != nil || membership.MemberDisabledAt != nil {
			continue
		}
		if selected != nil {
			return nil, ErrAmbiguousTeam
		}
		copy := membership
		selected = &copy
	}
	return selected, nil
}

// ResolveBillingAccount chooses the account used for model charging. Organization
// authorization remains ResolveUserTeam and never treats a private account as a team.
func ResolveBillingAccount(ctx context.Context, st PlatformStore, userID string) (*TeamMembership, error) {
	mode, err := st.GetBillingMode(ctx, userID)
	if err != nil {
		return nil, err
	}
	if mode == "personal" {
		team, err := st.GetPersonalAccount(ctx, userID)
		if err != nil || team == nil {
			return nil, err
		}
		return &TeamMembership{Team: *team, Role: MemberRoleOwner}, nil
	}
	return ResolveUserTeam(ctx, st, userID)
}
