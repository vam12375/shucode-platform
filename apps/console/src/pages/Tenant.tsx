import { formatCreditsDisplay } from "@shucode-platform/contracts/credits";
import { useCallback, useEffect, useState, type FormEvent } from "react";
import { Boxes, Building2, Settings2, ShieldCheck, UserCog, Users } from "lucide-react";
import { api, type ApiError } from "../api.js";
import { useAuth } from "../auth.js";
import { confirmDialog, toastErr, toastOk } from "../components/Feedback.js";
import { MfaSettings } from "../components/MfaSettings.js";
import { CreditRing } from "./organization-charts.js";
import "./polar-organization.css";
import { PageTitle } from "../components/Icon.js";
import { Chip, Notice, type ChipTone } from "../components/StatusChip.js";
import type { ConsoleTeam, ConsoleUser } from "../permissions.js";
import { formatShanghaiTime } from "../time.js";

interface Member {
  user: ConsoleUser;
  role: "owner" | "admin" | "member";
  joinedAt: string;
  memberDisabledAt: string | null;
  monthlyBudgetCredits: string;
}
interface Invitation {
  id: string;
  email: string;
  createdAt: string;
  expiresAt: string;
  acceptedAt: string | null;
  revokedAt: string | null;
}
interface Model {
  modelId: string;
  displayName: string;
  editing?: {
    available: boolean;
    reasoningLevels: Array<"low" | "medium" | "high">;
    unavailableReason?: "tool_call_required" | "model_config_invalid" | "upstream_unavailable";
  };
}
function editingModelSummary(editing: NonNullable<Model["editing"]>, allowed: boolean) {
  if (!editing.available) {
    switch (editing.unavailableReason) {
      case "tool_call_required": return { label: "缺少原生工具调用", detail: "请选择支持工具调用的文字模型" };
      case "model_config_invalid": return { label: "模型配置无效", detail: "核对文字输入输出和思考档位、输出限制" };
      case "upstream_unavailable": return { label: "上游不可用", detail: "检查供应商和路由是否启用、协议是否匹配" };
      default: return { label: "Agent 不可用", detail: "请核对模型能力" };
    }
  }
  const names = { low: "低", medium: "中", high: "高" };
  const levels = editing.reasoningLevels.map((level) => names[level]).filter(Boolean);
  return {
    label: allowed ? "Agent 可用" : "支持 Agent · 待勾选",
    detail: levels.length ? `思考强度 · ${levels.join(" / ")}` : "思考强度跟随模型",
  };
}

interface Policy {
  dailyBudgetCredits: string;
  monthlyBudgetCredits: string;
  allowedModelIds: string[];
  budgetAlertPercent: number;
  rpmLimit: number;
  tpmLimit: number;
  concurrencyLimit: number;
}
interface PolicySnapshot extends Policy {
  teamId: string;
  revision: number;
  availableModels: Model[];
}
interface CanvasToolPolicy {
  teamId: string;
  revision: number;
  enabled: boolean;
  allowedOperations: string[];
  requireStructureConfirmation: boolean;
  requireMediaConfirmation: boolean;
  maxMediaQuoteMicroPerOperation: number | null;
  maxMediaOperationsPerDay: number | null;
  maxConcurrentMediaOperations: number | null;
}
const EMPTY_POLICY: Policy = {
  dailyBudgetCredits: "",
  monthlyBudgetCredits: "",
  allowedModelIds: [],
  budgetAlertPercent: 80,
  rpmLimit: 0,
  tpmLimit: 0,
  concurrencyLimit: 0,
};

function policyChanges(base: Policy, draft: Policy): Partial<Policy> {
  return Object.fromEntries((Object.keys(EMPTY_POLICY) as Array<keyof Policy>)
    .filter((key) => JSON.stringify(base[key]) !== JSON.stringify(draft[key]))
    .map((key) => [key, draft[key]]));
}

async function readPolicy(teamId: string): Promise<PolicySnapshot> {
  const policy = await api<PolicySnapshot>(`/teams/${teamId}/policy`);
  if (policy.teamId !== teamId || !Number.isSafeInteger(policy.revision) || policy.revision < 0) {
    throw new Error("未取得当前团队的策略版本，请重新读取。");
  }
  return policy;
}
function checkedCanvasPolicy(teamId: string, policy: CanvasToolPolicy): CanvasToolPolicy {
  if (policy.teamId !== teamId || !Number.isSafeInteger(policy.revision) || policy.revision < 0) {
    throw new Error("未取得当前团队的画布策略版本，请重新读取。");
  }
  return policy;
}
const CANVAS_TOOL_OPERATIONS = [
  ["add_node", "新增节点"],
  ["update_node", "编辑节点"],
  ["move_node", "移动节点"],
  ["connect", "建立连线"],
  ["disconnect", "断开连线"],
  ["remove_nodes", "删除节点"],
  ["generate_media", "生成图片或视频"],
] as const;
function errorMessage(error: unknown): string {
  return error instanceof Error ? error.message : "操作失败";
}
function money(value?: string): string {
  return formatCreditsDisplay(Number(value) || 0);
}

export function TenantPage({ section }: { section: string }) {
  const { teamId, team: sessionTeam, canManagePlatform, refreshSession } = useAuth();
  const [team, setTeam] = useState<ConsoleTeam | null>(null);
  const [members, setMembers] = useState<Member[]>([]);
  const [invitations, setInvitations] = useState<Invitation[]>([]);
  const [editingOnly, setEditingOnly] = useState(false);
  const [modelQuery, setModelQuery] = useState("");
  const [policy, setPolicy] = useState<Policy>(EMPTY_POLICY);
  const [policyBase, setPolicyBase] = useState<PolicySnapshot | null>(null);
  const [policyError, setPolicyError] = useState("");
  const [policyConflict, setPolicyConflict] = useState(false);
  const [policyAttempt, setPolicyAttempt] = useState(0);
  const policyReady = policyBase !== null && policyBase.teamId === teamId;
  const models = policyReady ? policyBase.availableModels : [];
  const modelFilter = modelQuery.trim().toLowerCase();
  const hasEditingInfo = models.some(model => model.editing);
  const editingModels = models.filter(model => model.editing?.available);
  const allowed = (model: Model) => !policy.allowedModelIds.length || policy.allowedModelIds.includes(model.modelId);
  const allowedEditing = editingModels.filter(allowed).length;
  // 切换团队后若没有候选，保留完整清单和排查提示，避免空筛选遮住不可用原因。
  const filterEditing = editingOnly && editingModels.length > 0;
  const visibleModels = (filterEditing ? editingModels : models).filter(model =>
    [model.modelId, model.displayName].some(value => value.toLowerCase().includes(modelFilter)),
  );
  const [canvasSnapshot, setCanvasPolicy] = useState<CanvasToolPolicy | null>(null);
  const canvasPolicy = canvasSnapshot?.teamId === teamId ? canvasSnapshot : null;
  const [canvasError, setCanvasError] = useState("");
  const [canvasAttempt, setCanvasAttempt] = useState(0);
  const [notifications, setNotifications] = useState<
    Array<{ kind: string; message: string; tone: string }>
  >([]);
  const [budgets, setBudgets] = useState<Record<string, string>>({});
  const [name, setName] = useState("");
  const [email, setEmail] = useState("");
  const [inviteUrl, setInviteUrl] = useState("");
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const load = useCallback(async (signal?: AbortSignal) => {
    if (!teamId || section === "policy") return;
    try {
      const [detail, invitationData, noticeData] =
        await Promise.all([
          api<{ team: ConsoleTeam; members: Member[] }>(`/teams/${teamId}`, { signal }),
          section === "members"
            ? api<{ invitations: Invitation[] }>(`/teams/${teamId}/invitations`, { signal })
            : Promise.resolve(null),
          section === "team"
            ? api<{
                notifications: Array<{
                  kind: string;
                  message: string;
                  tone: string;
                }>;
              }>(`/teams/${teamId}/notifications`, { signal })
            : Promise.resolve(null),
        ]);
      if (signal?.aborted) return;
      setTeam(detail.team);
      setName(detail.team.name);
      setMembers(detail.members);
      setBudgets(
        Object.fromEntries(
          detail.members.map((item) => [
            item.user.id,
            item.monthlyBudgetCredits ?? "",
          ]),
        ),
      );
      if (invitationData) setInvitations(invitationData.invitations);
      if (noticeData) setNotifications(noticeData.notifications);
      setError("");
    } catch (e) {
      if (!signal?.aborted) setError(errorMessage(e));
    }
  }, [teamId, section]);
  useEffect(() => {
    const controller = new AbortController();
    setError("");
    void load(controller.signal);
    return () => controller.abort();
  }, [load]);
  useEffect(() => {
    let current = true;
    setPolicyBase(null);
    setPolicyError("");
    setPolicyConflict(false);
    if (teamId && (section === "team" || section === "policy")) {
      // 概览的预算与可用模型依赖消费策略，不能只在编辑页加载。
      void readPolicy(teamId).then((snapshot) => {
        if (current) {
          setPolicyBase(snapshot);
          setPolicy(snapshot);
        }
      }).catch((cause) => { if (current) setPolicyError(errorMessage(cause)); });
    }
    return () => { current = false; };
  }, [teamId, section, policyAttempt]);
  useEffect(() => {
    let current = true;
    setCanvasPolicy(null);
    setCanvasError("");
    // 画布策略编辑器位于预算页，误绑到团队设置会令直达用户永远拿空草稿和版本 0 提交。
    if (teamId && section === "policy") {
      void api<CanvasToolPolicy>(`/teams/${teamId}/canvas-tool-policy`)
        .then((snapshot) => { if (current) setCanvasPolicy(checkedCanvasPolicy(teamId, snapshot)); })
        .catch((cause) => { if (current) setCanvasError(errorMessage(cause)); });
    }
    return () => { current = false; };
  }, [teamId, section, canvasAttempt]);
  const saveCanvasPolicy = async () => {
    if (!canvasPolicy || busy) return;
    setBusy(true);
    try {
      const saved = await api<CanvasToolPolicy>(`/teams/${teamId}/canvas-tool-policy`, {
        method: "PUT",
        headers: { "if-match": `"canvas-tool-${canvasPolicy.revision}"` },
        body: JSON.stringify({
          enabled: canvasPolicy.enabled,
          allowedOperations: canvasPolicy.allowedOperations,
          maxMediaQuoteMicroPerOperation: canvasPolicy.maxMediaQuoteMicroPerOperation,
          maxMediaOperationsPerDay: canvasPolicy.maxMediaOperationsPerDay,
          maxConcurrentMediaOperations: canvasPolicy.maxConcurrentMediaOperations,
        }),
      });
      // 采用服务端递增后的版本，连续保存时不能继续使用上次的 If-Match。
      setCanvasPolicy(checkedCanvasPolicy(teamId, saved));
      setCanvasError("");
      toastOk("门道协作策略已保存");
    } catch (cause) {
      setCanvasError(errorMessage(cause));
    } finally {
      setBusy(false);
    }
  };
  const savePolicy = async () => {
    if (!policyReady || busy || policyConflict) return;
    const changes = policyChanges(policyBase, policy);
    if (!Object.keys(changes).length) return;
    setBusy(true);
    try {
      const saved = await api<PolicySnapshot>(`/teams/${teamId}/policy`, {
        method: "PUT", body: JSON.stringify({ expectedRevision: policyBase.revision, ...changes }),
      });
      const next = { ...saved, availableModels: policyBase.availableModels };
      setPolicyBase(next);
      setPolicy(next);
      setPolicyError("");
      toastOk("团队策略已保存");
    } catch (cause) {
      setPolicyConflict((cause as ApiError).code === 409);
      setPolicyError(errorMessage(cause));
    } finally {
      setBusy(false);
    }
  };
  const refreshPolicyDraft = async () => {
    if (!policyReady || busy) return;
    setBusy(true);
    try {
      const latest = await readPolicy(teamId);
      setPolicy({ ...latest, ...policyChanges(policyBase, policy) });
      setPolicyBase(latest);
      setPolicyError("");
      setPolicyConflict(false);
      toastOk("已读取最新策略，请核对保留的本地修改后保存");
    } catch (cause) {
      setPolicyError(errorMessage(cause));
    } finally {
      setBusy(false);
    }
  };
  const run = async (action: () => Promise<unknown>, message: string) => {
    setBusy(true);
    try {
      await action();
      await load();
      await refreshSession();
      toastOk(message);
    } catch (e) {
      toastErr(errorMessage(e));
    } finally {
      setBusy(false);
    }
  };
  if (!teamId)
    return (
      <Notice k="尚未加入团队">
        请联系团队管理员获取邀请链接。你仍可查看本人设备、修改个人资料。
      </Notice>
    );
  const currentTeam = section === "policy" ? sessionTeam ?? team : team;
  const title =
    section === "members"
      ? "成员管理"
      : section === "policy"
        ? "预算与限制"
        : section === "team-settings"
          ? "团队设置"
          : "团队概览";
  const titleIcon =
    section === "members"
      ? Users
      : section === "policy"
        ? ShieldCheck
        : section === "team-settings"
          ? Settings2
          : Building2;
  return (
    <div className="organization-tenant-page">
      <header className="page-head">
        <div>
          <p className="eyebrow">团队工作台 / {currentTeam?.name ?? "加载中"}</p>
          <PageTitle icon={titleIcon}>{title}</PageTitle>
        </div>
        <span className="readout">仅当前团队{team ? ` · ${members.length} 位成员` : ""}</span>
      </header>
      {error ? (
        <Notice tone="stop" k="加载失败">
          {error}
        </Notice>
      ) : null}
      {section === "team" && team ? (
        <>
          {policyError && <Notice tone="stop" k="消费策略">
            {policyError} <button type="button" className="btn btn-ghost" onClick={() => setPolicyAttempt((value) => value + 1)}>重新读取策略</button>
          </Notice>}
          {notifications.map((notice, index) => (
            <Notice
              key={`${notice.kind}:${index}`}
              tone={notice.tone === "stop" ? "stop" : undefined}
              k="团队提醒"
            >
              {notice.message}
            </Notice>
          ))}
          <section className="pane">
            <div className="pane-h">
              <h2>团队额度</h2>
              <Chip tone={team.unlimited ? "mute" : "ok"}>
                {team.unlimited ? "不限额度" : "已获批额度"}
              </Chip>
            </div>
            <div className="pane-b organization-tenant-credit">
              <CreditRing
                used={Number(team.usedCredits)}
                quota={team.unlimited ? null : Number(team.quotaCredits)}
              />
              <p className="readout">
                已消费 {money(team.usedCredits)} credit ·{" "}
                {team.unlimited
                  ? "额度不限"
                  : `剩余 ${money(String(Number(team.quotaCredits) - Number(team.usedCredits)))} credit`}
              </p>
              <p className="readout">
                增加团队总额度可提交人工额度申请。团队预算用于限制消费，不能增加可用余额。
              </p>
            </div>
          </section>
          <section className="stat-grid">
            <div className="stat-card">
              <p className="stat-label">每日预算</p>
              <p className="stat-value">
                {!policyReady ? "—" : policyBase.dailyBudgetCredits
                  ? `${money(policyBase.dailyBudgetCredits)} credit`
                  : "不限"}
              </p>
            </div>
            <div className="stat-card">
              <p className="stat-label">每月预算</p>
              <p className="stat-value">
                {!policyReady ? "—" : policyBase.monthlyBudgetCredits
                  ? `${money(policyBase.monthlyBudgetCredits)} credit`
                  : "不限"}
              </p>
            </div>
            <div className="stat-card">
              <p className="stat-label">可用模型</p>
              <p className="stat-value">
                {policyReady ? policyBase.allowedModelIds.length || models.length : "—"}
                <span className="unit">个</span>
              </p>
            </div>
            <div className="stat-card">
              <p className="stat-label">平台速率上限</p>
              <p className="stat-sub">
                {team.rpmLimit || "不限"} RPM · {team.tpmLimit || "不限"} TPM
                <br />
                {team.concurrencyLimit || "不限"} 并发
              </p>
            </div>
          </section>
          <div className="form-row">
            <a className="btn btn-ghost" href="#/members">
              管理成员
            </a>
            <a className="btn btn-ghost" href="#/usage">
              查看消费明细
            </a>
            <a className="btn btn-ghost" href="#/quota-requests">
              申请额度
            </a>
            <a className="btn btn-ghost" href="#/policy">
              调整预算
            </a>
          </div>
        </>
      ) : null}
      {section === "members" ? (
        <>
          <Notice k="成员访问">
            暂停或移除只影响本团队访问。成员账号、密码及其他团队权益由成员本人和平台管理。
          </Notice>
          <section className="pane">
            <div className="pane-h">
              <h2>团队成员</h2>
              <span className="readout">月预算留空不限 · 0 停止消费</span>
            </div>
            <div className="table-scroll">
              <table className="table">
                <thead>
                  <tr>
                    <th>成员</th>
                    <th>身份</th>
                    <th>状态</th>
                    <th>每月预算（credit）</th>
                    <th>操作</th>
                  </tr>
                </thead>
                <tbody>
                  {members.map((member) => (
                    <tr key={member.user.id}>
                      <td>
                        <b>{member.user.displayName || member.user.email}</b>
                        <div className="readout">{member.user.email}</div>
                      </td>
                      <td>
                        {member.role === "owner"
                          ? "所有者"
                          : member.role === "admin"
                            ? "管理员"
                            : "成员"}
                      </td>
                      <td>
                        <Chip tone={member.memberDisabledAt ? "mute" : "ok"}>
                          {member.memberDisabledAt ? "已暂停" : "正常"}
                        </Chip>
                      </td>
                      <td>
                        <div className="form-row">
                          <input
                            className="input"
                            type="number"
                            min="0"
                            step="0.00000001"
                            aria-label={`${member.user.email}的月预算`}
                            value={budgets[member.user.id] ?? ""}
                            placeholder="不限"
                            onChange={(e) =>
                              setBudgets({
                                ...budgets,
                                [member.user.id]: e.target.value,
                              })
                            }
                            style={{ width: 130 }}
                          />
                          <button
                            className="btn btn-ghost btn-sm"
                            disabled={busy}
                            onClick={() =>
                              void run(
                                () =>
                                  api(
                                    `/teams/${teamId}/members/${member.user.id}`,
                                    {
                                      method: "PATCH",
                                      body: JSON.stringify({
                                        monthlyBudgetCredits:
                                          budgets[member.user.id] ?? "",
                                      }),
                                    },
                                  ),
                                "成员预算已保存",
                              )
                            }
                          >
                            保存
                          </button>
                        </div>
                      </td>
                      <td>
                        <div className="form-row">
                          <button
                            className="btn btn-ghost btn-sm"
                            disabled={
                              busy || (!canManagePlatform && member.role !== "member")
                            }
                            onClick={() =>
                              void run(
                                () =>
                                  api(
                                    `/teams/${teamId}/members/${member.user.id}`,
                                    {
                                      method: "PATCH",
                                      body: JSON.stringify({
                                        disabled: !member.memberDisabledAt,
                                      }),
                                    },
                                  ),
                                "成员访问状态已更新",
                              )
                            }
                          >
                            {member.memberDisabledAt ? "恢复" : "暂停"}
                          </button>
                          <button
                            className="btn btn-danger btn-sm"
                            disabled={
                              busy || (!canManagePlatform && member.role !== "member")
                            }
                            onClick={async () => {
                              const result = await confirmDialog({
                                title: `移除 ${member.user.email}？`,
                                message: "该成员将失去本团队访问权限。",
                                danger: true,
                                confirmText: "移除",
                              });
                              if (result.confirmed)
                                void run(
                                  () =>
                                    api(
                                      `/teams/${teamId}/members/${member.user.id}`,
                                      { method: "DELETE" },
                                    ),
                                  "成员已移除",
                                );
                            }}
                          >
                            移除
                          </button>
                        </div>
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          </section>
          <section className="pane">
            <div className="pane-h">
              <h2>邀请成员</h2>
              <span className="readout">邀请加入当前团队</span>
            </div>
            <div className="pane-b">
              <form
                className="form-row"
                onSubmit={(event) => {
                  event.preventDefault();
                  void run(async () => {
                    const data = await api<{
                      invitation: Invitation;
                      inviteUrl: string;
                    }>(`/teams/${teamId}/invitations`, {
                      method: "POST",
                      body: JSON.stringify({ email }),
                    });
                    setInviteUrl(
                      new URL(data.inviteUrl, window.location.origin).href,
                    );
                    setEmail("");
                  }, "邀请链接已创建");
                }}
              >
                <input
                  className="input"
                  type="email"
                  required
                  placeholder="成员邮箱"
                  aria-label="受邀成员邮箱"
                  value={email}
                  onChange={(e) => setEmail(e.target.value)}
                />
                <button className="btn" disabled={busy}>
                  创建邀请链接
                </button>
              </form>
              <p className="readout">
                复制链接并自行分享给受邀成员。链接绑定上述邮箱并有有效期。
              </p>
              {inviteUrl ? (
                <div className="form-row">
                  <input
                    className="input invite-url"
                    aria-label="邀请链接"
                    value={inviteUrl}
                    readOnly
                  />
                  <button
                    className="btn btn-ghost"
                    onClick={() =>
                      void navigator.clipboard
                        .writeText(inviteUrl)
                        .then(() => toastOk("邀请链接已复制"))
                        .catch(() => toastErr("复制失败，请选中链接手动复制"))
                    }
                  >
                    复制链接
                  </button>
                </div>
              ) : null}
            </div>
            <div className="table-scroll">
              <table className="table">
                <thead>
                  <tr>
                    <th>邮箱</th>
                    <th>有效期</th>
                    <th>状态</th>
                    <th>操作</th>
                  </tr>
                </thead>
                <tbody>
                  {invitations.map((item) => {
                    const expired = Date.parse(item.expiresAt) <= Date.now();
                    return (
                      <tr key={item.id}>
                        <td>{item.email}</td>
                        <td className="num">
                          {formatShanghaiTime(item.expiresAt)}
                        </td>
                        <td>
                          <Chip
                            tone={
                              item.acceptedAt
                                ? "ok"
                                : item.revokedAt || expired
                                  ? "mute"
                                  : "info"
                            }
                          >
                            {item.acceptedAt
                              ? "已接受"
                              : item.revokedAt
                                ? "已撤回"
                                : expired
                                  ? "已过期"
                                  : "待接受"}
                          </Chip>
                        </td>
                        <td>
                          {!item.acceptedAt && !item.revokedAt && !expired ? (
                            <button
                              className="btn btn-ghost btn-sm"
                              disabled={busy}
                              onClick={() =>
                                void run(
                                  () =>
                                    api(
                                      `/teams/${teamId}/invitations/${item.id}/revoke`,
                                      { method: "POST" },
                                    ),
                                  "邀请已撤回",
                                )
                              }
                            >
                              撤回
                            </button>
                          ) : (
                            "—"
                          )}
                        </td>
                      </tr>
                    );
                  })}
                  {invitations.length === 0 ? (
                    <tr>
                      <td colSpan={4} className="readout">
                        暂无邀请。
                      </td>
                    </tr>
                  ) : null}
                </tbody>
              </table>
            </div>
          </section>
        </>
      ) : null}
      {section === "policy" ? (
        <>
        <section className="pane">
          <div className="pane-h">
            <h2>消费策略</h2>
            <span className="readout">预算按团队计费口径执行</span>
          </div>
          {policyError && <Notice tone="stop" k="消费策略">{policyError}</Notice>}
          {!policyReady ? (
            <div className="pane-b readout">{policyError
              ? <button type="button" className="btn btn-ghost" onClick={() => setPolicyAttempt((value) => value + 1)}>重新读取策略</button>
              : "正在读取消费策略…"}</div>
          ) : (
          <form
            className="pane-b tenant-form"
            onSubmit={(e) => {
              e.preventDefault();
              void savePolicy();
            }}
          >
            <label>
              每日预算（credit）
              <input
                className="input"
                type="number"
                min="0"
                step="0.00000001"
                placeholder="留空不限"
                value={policy.dailyBudgetCredits ?? ""}
                disabled={busy}
                onChange={(e) =>
                  setPolicy({ ...policy, dailyBudgetCredits: e.target.value })
                }
              />
            </label>
            <label>
              每月预算（credit）
              <input
                className="input"
                type="number"
                min="0"
                step="0.00000001"
                placeholder="留空不限"
                value={policy.monthlyBudgetCredits ?? ""}
                disabled={busy}
                onChange={(e) =>
                  setPolicy({ ...policy, monthlyBudgetCredits: e.target.value })
                }
              />
            </label>
            <label>
              预算提醒阈值（%）
              <input
                className="input"
                type="number"
                min="1"
                max="100"
                required
                value={policy.budgetAlertPercent}
                disabled={busy}
                onChange={(e) =>
                  setPolicy({
                    ...policy,
                    budgetAlertPercent: Number(e.target.value),
                  })
                }
              />
            </label>
            <p className="readout">
              预算留空表示不额外限制，0 表示停止消费；团队总额度仍由平台控制。
            </p>
            <fieldset disabled={busy}>
              <legend>团队速率限制</legend>
              <p className="readout">
                0
                继承平台上限。实际取团队限制与平台上限中较小的非零值，无法放大平台上限；平台上限为不限时，可设置团队限制。
              </p>
              {currentTeam ? (
                <p className="readout">
                  平台上限：{currentTeam.rpmLimit || "不限"} RPM · {currentTeam.tpmLimit || "不限"} TPM · {currentTeam.concurrencyLimit || "不限"} 并发
                </p>
              ) : null}
              <div className="tenant-rate-limits">
                {(
                  [
                    ["rpmLimit", "每分钟请求数（RPM）"],
                    ["tpmLimit", "每分钟 Token（TPM）"],
                    ["concurrencyLimit", "同时请求数"],
                  ] as const
                ).map(([field, label]) => (
                  <label key={field}>
                    {label}
                    <input
                      className="input"
                      type="number"
                      min="0"
                      max="1000000"
                      step="1"
                      required
                      value={policy[field]}
                      onChange={(event) =>
                        setPolicy({
                          ...policy,
                          [field]: Number(event.target.value),
                        })
                      }
                    />
                  </label>
                ))}
              </div>
            </fieldset>
            <fieldset disabled={busy}>
              <legend>模型白名单</legend>
              <div className="agent-policy-bar">
                <input className="input" type="search" value={modelQuery} aria-label="筛选白名单"
                  placeholder="按名称或模型 ID 查找" onChange={event => setModelQuery(event.target.value)}
                  onKeyDown={event => { if (event.key === "Enter") event.preventDefault(); }} />
                {hasEditingInfo && <>
                  <button type="button" className={filterEditing ? "btn btn-sm" : "btn btn-ghost btn-sm"}
                    disabled={!editingModels.length} aria-pressed={filterEditing}
                    onClick={() => setEditingOnly(!filterEditing)}>仅看支持的模型</button>
                  <Chip tone={allowedEditing ? "ok" : "mute"}>
                    {`MG 创作与剪辑 Agent 授权 ${allowedEditing} / ${editingModels.length}`}
                  </Chip>
                </>}
                <Chip tone={policy.allowedModelIds.length ? "ok" : "mute"}>
                  {policy.allowedModelIds.length
                    ? `仅允许已选 ${policy.allowedModelIds.length} 项`
                    : "允许全部开放模型"}
                </Chip>
              </div>
              <p className="readout">
                未勾选时允许全部开放模型，勾选后仅允许所选模型。MG 创作与剪辑共用支持原生工具调用的文字模型。
                {canManagePlatform && <a href="#/models">查看模型目录</a>}
              </p>
              {hasEditingInfo && !allowedEditing && (
                <Notice k="MG 创作与剪辑暂不可用">
                  {editingModels.length
                    ? "请勾选至少一个支持 Agent 的模型并保存消费策略。"
                    : "当前没有支持 Agent 的模型，请联系平台管理员核对模型能力和上游路由。"}
                </Notice>
              )}
              {!policy.allowedModelIds.length && policyBase.allowedModelIds.length > 0 &&
                <Notice k="授权范围扩大">保存后团队将能使用全部开放模型。</Notice>}
              <div className="agent-policy-models">
                {!visibleModels.length && <span className="readout">没有匹配的模型</span>}
                {visibleModels.map((model) => {
                  const summary = model.editing && editingModelSummary(model.editing, allowed(model));
                  return <label key={model.modelId}>
                    <input
                      type="checkbox"
                      checked={policy.allowedModelIds.includes(model.modelId)}
                      onChange={(e) =>
                        setPolicy({
                          ...policy,
                          allowedModelIds: e.target.checked
                            ? [...policy.allowedModelIds, model.modelId]
                            : policy.allowedModelIds.filter(
                                (id) => id !== model.modelId,
                              ),
                        })
                      }
                    />
                    <span>
                      <strong>{model.displayName || model.modelId}</strong>
                      {model.displayName !== model.modelId && <small>{model.modelId}</small>}
                      {summary && <span className="agent-policy-detail">
                        <Chip tone={model.editing?.available && allowed(model) ? "ok" : "mute"}>{summary.label}</Chip>
                        <small>{summary.detail}</small>
                      </span>}
                    </span>
                  </label>;
                })}
              </div>
            </fieldset>
            {policyConflict && <button type="button" className="btn btn-ghost" disabled={busy} onClick={() => void refreshPolicyDraft()}>读取最新版并保留本地修改</button>}
            <button className="btn" disabled={busy || policyConflict || !Object.keys(policyChanges(policyBase, policy)).length}>
              {busy ? "保存中…" : "保存消费策略"}
            </button>
          </form>)}
        </section>
        <section className="pane">
          <div className="pane-h">
            <h2>门道自然语言画布协作策略</h2>
            <span className="readout">工具与单次报价限制已在服务端执行</span>
          </div>
          {canvasError && <Notice tone="stop" k="画布策略">
            {canvasError} <button type="button" className="btn btn-ghost" disabled={busy} onClick={() => setCanvasAttempt((value) => value + 1)}>重新读取画布策略</button>
          </Notice>}
          {!canvasPolicy ? (!canvasError && <div className="pane-b readout">正在读取画布策略…</div>) : (
          <form
            className="pane-b tenant-form"
            onSubmit={(event) => {
              event.preventDefault();
              void saveCanvasPolicy();
            }}
          >
            <p className="readout" role="status">
              启用状态、操作白名单和单次媒体报价上限会在门道自然语言画布协作触发媒体报价与生成时由服务端复核；手动 Canvas 生图仍走既有媒体规则。客户端还需读取策略以决定是否开放自然语言画布协作。每日操作数和并发上限目前只保存，尚未作为准入限制执行。
            </p>
            <label className="model-checkboxes">
              <input
                type="checkbox"
                checked={canvasPolicy.enabled}
                disabled={busy}
                onChange={(event) =>
                  setCanvasPolicy({ ...canvasPolicy, enabled: event.target.checked })
                }
              />
              允许门道使用自然语言操作画布
            </label>
            <fieldset disabled={busy}>
              <legend>允许的操作</legend>
              <p className="readout">服务端会复核自然语言工具触发的媒体生成；节点和连线操作由客户端 Host 校验。</p>
              <div className="model-checkboxes">
                {CANVAS_TOOL_OPERATIONS.map(([operation, label]) => (
                  <label key={operation}>
                    <input
                      type="checkbox"
                      checked={canvasPolicy.allowedOperations.includes(operation)}
                      onChange={(event) =>
                        setCanvasPolicy({
                          ...canvasPolicy,
                          allowedOperations: event.target.checked
                            ? [...canvasPolicy.allowedOperations, operation]
                            : canvasPolicy.allowedOperations.filter((item) => item !== operation),
                        })
                      }
                    />
                    {label}
                  </label>
                ))}
              </div>
            </fieldset>
            <fieldset disabled={busy}>
              <legend>确认与媒体上限</legend>
              <p className="readout">
                结构修改和媒体生成始终需要用户确认，团队策略不能关闭。单次报价上限会在门道自然语言画布媒体入口执行；每日与并发上限尚未接入原子计数。
              </p>
              <div className="tenant-rate-limits">
                {(
                  [
                    ["maxMediaQuoteMicroPerOperation", "单次媒体报价上限（微 credit）"],
                    ["maxMediaOperationsPerDay", "每日媒体操作上限（暂不执行）"],
                    ["maxConcurrentMediaOperations", "并发媒体操作上限（暂不执行）"],
                  ] as const
                ).map(([field, label]) => (
                  <label key={field}>
                    {label}
                    <input
                      className="input"
                      type="number"
                      min="0"
                      max="1000000000000"
                      step="1"
                      placeholder="不额外限制"
                      value={canvasPolicy[field] ?? ""}
                      onChange={(event) =>
                        setCanvasPolicy({
                          ...canvasPolicy,
                          [field]: event.target.value === "" ? null : Number(event.target.value),
                        })
                      }
                    />
                  </label>
                ))}
              </div>
            </fieldset>
            <button className="btn" disabled={busy}>
              {busy ? "保存中…" : "保存门道画布策略"}
            </button>
          </form>)}
        </section>
        </>
      ) : null}
      {section === "team-settings" ? (
        <section className="pane">
          <div className="pane-h">
            <h2>团队资料</h2>
          </div>
          <form
            className="pane-b tenant-form"
            onSubmit={(e) => {
              e.preventDefault();
              void run(async () => {
                await api(`/teams/${teamId}`, {
                  method: "PATCH",
                  body: JSON.stringify({ name }),
                });
                await refreshSession();
              }, "团队名称已更新");
            }}
          >
            <label>
              团队名称
              <input
                className="input"
                required
                maxLength={120}
                value={name}
                onChange={(e) => setName(e.target.value)}
              />
            </label>
            <p className="readout">
              额度、管理员任免与平台速率上限由平台管理员管理。
            </p>
            <button className="btn" disabled={busy}>
              保存团队资料
            </button>
          </form>
        </section>
      ) : null}
    </div>
  );
}

type ProbeKind =
  | "ok"
  | "timeout"
  | "network"
  | "auth"
  | "rate_limited"
  | "not_found"
  | "config"
  | "stream"
  | "upstream_error"
  | "not_configured";

interface ProbeResult {
  modelId: string;
  ok: boolean;
  kind: ProbeKind;
  status: number | null;
  firstTokenMs: number | null;
  totalMs: number;
  testedAt: string;
}

interface ProbeEntry {
  ok: boolean;
  kind: ProbeKind;
  status: number | null;
  firstTokenMs: number | null;
  totalMs: number;
  testedAt: string;
}

const PROBE_HISTORY_LIMIT = 12;

function isProbeEntry(value: unknown): value is ProbeEntry {
  if (!value || typeof value !== "object") return false;
  const entry = value as Record<string, unknown>;
  return (
    typeof entry.ok === "boolean" &&
    typeof entry.kind === "string" &&
    typeof entry.totalMs === "number" &&
    typeof entry.testedAt === "string"
  );
}

function readProbeHistory(key: string): Record<string, ProbeEntry[]> {
  try {
    const raw = window.localStorage.getItem(key);
    if (!raw) return {};
    const parsed: unknown = JSON.parse(raw);
    if (!parsed || typeof parsed !== "object" || Array.isArray(parsed)) return {};
    const history: Record<string, ProbeEntry[]> = {};
    for (const [modelId, value] of Object.entries(
      parsed as Record<string, unknown>,
    )) {
      if (!Array.isArray(value)) continue;
      const entries = value
        .filter(isProbeEntry)
        .slice(-PROBE_HISTORY_LIMIT);
      if (entries.length > 0) history[modelId] = entries;
    }
    return history;
  } catch {
    return {};
  }
}

function probeLabel(entry: ProbeEntry): string {
  if (entry.ok) return "可用";
  switch (entry.kind) {
    case "timeout":
      return "超时";
    case "network":
      return "不可达";
    case "auth":
      return "凭据异常";
    case "rate_limited":
      return "上游限流";
    case "not_found":
      return "模型不存在";
    case "not_configured":
      return "未配置上游";
    case "config":
      return "平台配置异常";
    case "stream":
      return "响应中断";
    case "upstream_error":
      return entry.status ? `上游 ${entry.status}` : "上游异常";
    default:
      return "不可用";
  }
}

function probeTone(entry: ProbeEntry): ChipTone {
  if (entry.ok) return "ok";
  if (entry.kind === "not_configured") return "mute";
  if (entry.kind === "rate_limited") return "hot";
  return "stop";
}

function formatLatency(ms: number | null): string {
  if (ms === null) return "—";
  if (ms < 1000) return `${Math.max(0, Math.round(ms))} ms`;
  return `${(ms / 1000).toFixed(ms < 10_000 ? 2 : 1)} s`;
}

function availabilityOf(entries: ProbeEntry[]): number | null {
  if (entries.length === 0) return null;
  const ok = entries.filter((entry) => entry.ok).length;
  return Math.round((ok / entries.length) * 100);
}

export function CatalogPage() {
  const { user, teamId, canManagePlatform } = useAuth();
  const [models, setModels] = useState<Model[]>([]);
  const [history, setHistory] = useState<Record<string, ProbeEntry[]>>({});
  const [testing, setTesting] = useState<Set<string>>(() => new Set());
  const [error, setError] = useState("");
  // 测试记录跟账号/团队绑定，避免切换身份后看到别人的探测历史。
  const storageKey = `shucode.catalog.probes.v1:${user.id}:${teamId || "platform"}`;
  useEffect(() => {
    api<{ models: Model[] }>("/models")
      .then((data) => {
        setModels(data.models);
        setError("");
      })
      .catch((e) => setError(errorMessage(e)));
  }, [teamId]);
  useEffect(() => {
    setHistory(readProbeHistory(storageKey));
  }, [storageKey]);

  const recordProbe = (result: ProbeResult) => {
    const entry: ProbeEntry = {
      ok: result.ok,
      kind: result.kind,
      status: result.status,
      firstTokenMs: result.firstTokenMs,
      totalMs: result.totalMs,
      testedAt: result.testedAt,
    };
    setHistory((previous) => {
      const next = {
        ...previous,
        [result.modelId]: [
          ...(previous[result.modelId] ?? []),
          entry,
        ].slice(-PROBE_HISTORY_LIMIT),
      };
      try {
        window.localStorage.setItem(storageKey, JSON.stringify(next));
      } catch {
        // 浏览器禁用本地存储时仅保留本次会话的内存记录。
      }
      return next;
    });
  };

  const runProbe = async (model: Model) => {
    const modelId = model.modelId;
    setTesting((previous) => new Set(previous).add(modelId));
    try {
      const result = await api<ProbeResult>(
        `/models/${encodeURIComponent(modelId)}/test`,
        { method: "POST" },
      );
      recordProbe(result);
    } catch (probeError) {
      toastErr(errorMessage(probeError), "测试未完成");
    } finally {
      setTesting((previous) => {
        const next = new Set(previous);
        next.delete(modelId);
        return next;
      });
    }
  };

  return (
    <div className="organization-tenant-page">
      <header className="page-head">
        <div>
          <p className="eyebrow">接入 / 模型目录</p>
          <PageTitle icon={Boxes}>可用模型</PageTitle>
        </div>
        <span className="readout">{models.length} 个模型 · 实测可用性</span>
      </header>
      {error ? <Notice tone="stop">{error}</Notice> : null}
      <Notice k="测试说明">
        {canManagePlatform
          ? "「测试」会发送最小推理请求，属于平台管理员诊断，不扣减团队额度。测试记录保存在本机浏览器。"
          : "模型诊断由平台管理员执行。请在客户端发起模型请求，实际用量计入团队共享额度。"}
      </Notice>
      <section className="pane">
        <div className="pane-h">
          <h2>模型目录</h2>
          <span className="readout">结果为点击测试时的快照，不持续轮询</span>
        </div>
        <div className="table-scroll">
          <table className="table probe-table">
            <thead>
              <tr>
                <th>模型</th>
                <th>状态</th>
                <th>首包</th>
                <th>总耗时</th>
                <th>可用性</th>
                <th>最近测试</th>
                <th aria-label="操作" />
              </tr>
            </thead>
            <tbody>
              {models.map((model) => {
                const entries = history[model.modelId] ?? [];
                const latest = entries[entries.length - 1];
                const availability = availabilityOf(entries);
                const attempted =
                  latest !== undefined &&
                  latest.kind !== "not_configured" &&
                  latest.kind !== "config";
                const busy = testing.has(model.modelId);
                return (
                  <tr key={model.modelId}>
                    <td className="probe-name">
                      <b>{model.displayName}</b>
                      <div className="readout">{model.modelId}</div>
                    </td>
                    <td>
                      {busy ? (
                        <Chip tone="info">测试中</Chip>
                      ) : latest ? (
                        <Chip
                          tone={probeTone(latest)}
                          title={`${probeLabel(latest)} · ${formatShanghaiTime(latest.testedAt)}`}
                        >
                          {probeLabel(latest)}
                        </Chip>
                      ) : (
                        <Chip tone="mute">未测试</Chip>
                      )}
                    </td>
                    <td className="num">
                      {latest?.ok ? formatLatency(latest.firstTokenMs) : "—"}
                    </td>
                    <td className="num">
                      {attempted ? formatLatency(latest.totalMs) : "—"}
                    </td>
                    <td>
                      <div className="probe-availability">
                        <span className="readout">
                          {availability === null ? "—" : `${availability}%`}
                        </span>
                        <div
                          className="probe-bars"
                          aria-label={
                            entries.length === 0
                              ? "暂无测试记录"
                              : `最近 ${entries.length} 次测试可用率 ${availability}%`
                          }
                        >
                          {entries.length === 0 ? (
                            <span className="probe-empty">暂无记录</span>
                          ) : (
                            entries.map((entry) => (
                              <span
                                key={entry.testedAt}
                                className={
                                  entry.ok ? "probe-bar ok" : "probe-bar stop"
                                }
                                title={`${formatShanghaiTime(entry.testedAt)} · ${probeLabel(entry)} · ${formatLatency(entry.totalMs)}`}
                              />
                            ))
                          )}
                        </div>
                      </div>
                    </td>
                    <td className="readout">
                      {latest
                        ? formatShanghaiTime(latest.testedAt).slice(5, 16)
                        : "—"}
                    </td>
                    <td className="probe-action">
                      {canManagePlatform ? (
                        <button
                          className="btn btn-ghost btn-sm"
                          disabled={busy}
                          onClick={() => void runProbe(model)}
                        >
                          {busy ? "测试中…" : "测试"}
                        </button>
                      ) : null}
                    </td>
                  </tr>
                );
              })}
              {models.length === 0 ? (
                <tr>
                  <td colSpan={7} className="readout">
                    当前暂无可用模型。
                  </td>
                </tr>
              ) : null}
            </tbody>
          </table>
        </div>
      </section>
    </div>
  );
}

export function ProfilePage() {
  const { user, canManagePlatform, refreshSession } = useAuth();
  const [displayName, setDisplayName] = useState(user.displayName);
  const [currentPassword, setCurrentPassword] = useState("");
  const [password, setPassword] = useState("");
  const [busy, setBusy] = useState(false);
  const save = async (event: FormEvent) => {
    event.preventDefault();
    setBusy(true);
    try {
      await api("/profile", {
        method: "PATCH",
        body: JSON.stringify({
          displayName,
          ...(password ? { currentPassword, password } : {}),
        }),
      });
      await refreshSession();
      setCurrentPassword("");
      setPassword("");
      toastOk(
        password ? "密码已更新，其他会话及设备凭据已撤销" : "个人资料已保存",
      );
    } catch (e) {
      toastErr(errorMessage(e));
    } finally {
      setBusy(false);
    }
  };
  return (
    <div className="organization-tenant-page">
      <header className="page-head">
        <div>
          <p className="eyebrow">账户 / 安全</p>
          <PageTitle icon={UserCog}>个人设置</PageTitle>
        </div>
      </header>
      <section className="pane">
        <div className="pane-h">
          <h2>个人资料与密码</h2>
        </div>
        <form className="pane-b tenant-form" onSubmit={(e) => void save(e)}>
          <label>
            邮箱
            <input className="input" readOnly value={user.email} />
          </label>
          <label>
            显示名称
            <input
              className="input"
              required
              maxLength={120}
              autoComplete="name"
              value={displayName}
              onChange={(e) => setDisplayName(e.target.value)}
            />
          </label>
          <label>
            当前密码
            <input
              className="input"
              type="password"
              autoComplete="current-password"
              required={Boolean(password)}
              value={currentPassword}
              onChange={(e) => setCurrentPassword(e.target.value)}
            />
          </label>
          <label>
            新密码
            <input
              className="input"
              type="password"
              minLength={canManagePlatform ? 12 : 10}
              autoComplete="new-password"
              placeholder="留空则不修改密码"
              value={password}
              onChange={(e) => setPassword(e.target.value)}
            />
          </label>
          <p className="readout">
            修改密码需要当前密码，并会撤销其他登录会话和已有设备凭据；设备需重新登录。
          </p>
          <button className="btn" disabled={busy}>
            {busy ? "保存中…" : "保存"}
          </button>
        </form>
      </section>
      {canManagePlatform ? <MfaSettings /> : null}
    </div>
  );
}
