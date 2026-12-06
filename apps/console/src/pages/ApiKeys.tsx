import { Clipboard, KeyRound, Plus, RefreshCw, Terminal, X } from "lucide-react";
import { useEffect, useId, useRef, useState, type FormEvent, type ReactNode } from "react";
import { api } from "../api.js";
import { confirmDialog, toastErr, toastOk } from "../components/Feedback.js";
import { Glyph, PageTitle } from "../components/Icon.js";
import { Chip, Notice } from "../components/StatusChip.js";
import { formatShanghaiTime } from "../time.js";
import "./api-keys.css";

interface KeyLimits {
  quotaCredits: string | null;
  window5hCredits: string | null;
  window1dCredits: string | null;
  window7dCredits: string | null;
  concurrencyLimit: number;
  ipAllowlist: string[];
  ipBlocklist: string[];
  allowedModels: string[];
}

interface KeySummary {
  id: string;
  name: string;
  hint: string;
  createdAt: string;
  expiresAt: string | null;
  revokedAt: string | null;
  lastUsedAt: string | null;
  requestCount: number;
  usedCredits: string;
  limits: KeyLimits;
}

interface KeysData {
  keys: KeySummary[];
  baseUrl: string;
}

interface CreatedKey {
  key: KeySummary;
  secret: string;
}

interface KeyLog {
  id: string;
  requestId: string;
  requestedAt: string;
  modelId: string;
  status: string;
  inputTokens: number;
  outputTokens: number;
  credits: string;
}

interface KeyUsage {
  logs: KeyLog[];
  nextCursor: string | null;
}

const apiKeysPath = "/api-keys";
const numberFormat = new Intl.NumberFormat("zh-CN");
const keyNameLimit = 80;
const timeLabel = (value: string) => formatShanghaiTime(value).slice(0, 16);
const errorText = (error: unknown, fallback: string) => error instanceof Error ? error.message : fallback;

function creditsLabel(value: string) {
  const [integer, fraction = ""] = value.split(".");
  const decimal = fraction.replace(/0+$/u, "");
  return numberFormat.format(BigInt(integer)) + (decimal ? "." + decimal : "");
}

// 限制表单的草稿值全部是字符串，提交前统一校验并转换，避免半截输入污染请求体。
interface LimitsDraft {
  quota: string;
  window5h: string;
  window1d: string;
  window7d: string;
  concurrency: string;
  ipAllow: string;
  ipBlock: string;
  models: string;
}

const emptyLimitsDraft: LimitsDraft = {
  quota: "", window5h: "", window1d: "", window7d: "", concurrency: "", ipAllow: "", ipBlock: "", models: "",
};
const creditInputPattern = /^\d{1,10}(?:\.\d{1,8})?$/u;
const maxListItems = 100;

function creditInput(value: string | null) {
  if (value === null) return "";
  return value.includes(".") ? value.replace(/\.?0+$/u, "") : value;
}

function draftFromLimits(limits: KeyLimits): LimitsDraft {
  return {
    quota: creditInput(limits.quotaCredits),
    window5h: creditInput(limits.window5hCredits),
    window1d: creditInput(limits.window1dCredits),
    window7d: creditInput(limits.window7dCredits),
    concurrency: limits.concurrencyLimit > 0 ? String(limits.concurrencyLimit) : "",
    ipAllow: limits.ipAllowlist.join("\n"),
    ipBlock: limits.ipBlocklist.join("\n"),
    models: limits.allowedModels.join("\n"),
  };
}

function parseListInput(raw: string) {
  return Array.from(new Set(raw.split(/[\s,;]+/u).filter(Boolean)));
}

function limitsPayload(draft: LimitsDraft): { payload: Record<string, unknown> } | { error: string } {
  const amounts: [keyof LimitsDraft, string, string][] = [
    ["quota", "quotaCredits", "累计额度"], ["window5h", "window5hCredits", "5 小时额度"],
    ["window1d", "window1dCredits", "单日额度"], ["window7d", "window7dCredits", "7 日额度"],
  ];
  const payload: Record<string, unknown> = {};
  for (const [field, key, label] of amounts) {
    const raw = draft[field].trim();
    if (!raw) {
      payload[key] = null;
      continue;
    }
    if (!creditInputPattern.test(raw) || Number(raw) <= 0) {
      return { error: label + "须为大于 0 的数值，最多 8 位小数；留空表示不限。" };
    }
    payload[key] = raw;
  }
  const concurrency = draft.concurrency.trim();
  if (concurrency && (!/^\d{1,4}$/u.test(concurrency) || Number(concurrency) > 1000)) {
    return { error: "并发上限须为 0–1000 的整数；留空或 0 表示不限。" };
  }
  payload.concurrencyLimit = concurrency ? Number(concurrency) : 0;
  for (const [field, key, label] of [
    ["ipAllow", "ipAllowlist", "IP 白名单"], ["ipBlock", "ipBlocklist", "IP 黑名单"], ["models", "allowedModels", "模型白名单"],
  ] as const) {
    const items = parseListInput(draft[field]);
    if (items.length > maxListItems) return { error: label + "最多 " + maxListItems + " 项。" };
    payload[key] = items;
  }
  return { payload };
}

function limitSummary(limits: KeyLimits) {
  const parts: string[] = [];
  if (limits.quotaCredits !== null) parts.push("累计 " + creditsLabel(limits.quotaCredits));
  if (limits.window5hCredits !== null) parts.push("5 小时 " + creditsLabel(limits.window5hCredits));
  if (limits.window1dCredits !== null) parts.push("单日 " + creditsLabel(limits.window1dCredits));
  if (limits.window7dCredits !== null) parts.push("7 日 " + creditsLabel(limits.window7dCredits));
  if (limits.concurrencyLimit > 0) parts.push("并发 " + limits.concurrencyLimit);
  if (limits.ipAllowlist.length) parts.push("IP 白名单 " + limits.ipAllowlist.length);
  if (limits.ipBlocklist.length) parts.push("IP 黑名单 " + limits.ipBlocklist.length);
  if (limits.allowedModels.length) parts.push("模型 " + limits.allowedModels.length);
  return parts.length ? parts.join(" · ") : "无限制";
}

function keyStatus(key: KeySummary, now: number): "revoked" | "expired" | "active" {
  if (key.revokedAt) return "revoked";
  if (key.expiresAt && Date.parse(key.expiresAt) <= now) return "expired";
  return "active";
}

async function copy(content: string, label: string) {
  try {
    await navigator.clipboard.writeText(content);
    toastOk(label + "已复制");
  } catch {
    toastErr("请选择内容并手动复制。", "无法复制 " + label);
  }
}

function KeyDialog({ title, children, onDismiss, busy = false, wide = false }: {
  title: string;
  children: ReactNode;
  onDismiss: () => void;
  busy?: boolean;
  wide?: boolean;
}) {
  const dialogRef = useRef<HTMLDialogElement>(null);
  const titleId = useId();
  useEffect(() => {
    const dialog = dialogRef.current;
    const opener = document.activeElement;
    dialog?.showModal();
    dialog?.querySelector<HTMLElement>("[data-key-dialog-focus]")?.focus();
    return () => {
      dialog?.close();
      if (opener instanceof HTMLElement && opener.isConnected) opener.focus();
    };
  }, []);

  return (
    <dialog
      ref={dialogRef}
      className={wide ? "key-dialog key-dialog--wide" : "key-dialog"}
      aria-labelledby={titleId}
      onCancel={(event) => {
        event.preventDefault();
        if (!busy) onDismiss();
      }}
    >
      <header className="key-dialog-head">
        <h2 id={titleId}>{title}</h2>
        <button className="btn btn-ghost btn-sm key-icon-button" type="button" aria-label="关闭" onClick={onDismiss} disabled={busy}>
          <Glyph icon={X} />
        </button>
      </header>
      {children}
    </dialog>
  );
}

function LimitsFields({ draft, onChange, disabled }: {
  draft: LimitsDraft;
  onChange: (next: LimitsDraft) => void;
  disabled: boolean;
}) {
  const bind = (key: keyof LimitsDraft) => ({
    value: draft[key],
    disabled,
    onChange: (event: { currentTarget: { value: string } }) => onChange({ ...draft, [key]: event.currentTarget.value }),
  });
  return (
    <div className="key-limits-grid">
      <label className="field">
        <span className="field-label">累计额度（credit）</span>
        <input className="input" inputMode="decimal" placeholder="不限" autoComplete="off" {...bind("quota")} />
      </label>
      <label className="field">
        <span className="field-label">并发上限</span>
        <input className="input" inputMode="numeric" placeholder="不限" autoComplete="off" {...bind("concurrency")} />
      </label>
      <label className="field">
        <span className="field-label">5 小时额度（credit）</span>
        <input className="input" inputMode="decimal" placeholder="不限" autoComplete="off" {...bind("window5h")} />
      </label>
      <label className="field">
        <span className="field-label">单日额度（credit）</span>
        <input className="input" inputMode="decimal" placeholder="不限" autoComplete="off" {...bind("window1d")} />
      </label>
      <label className="field">
        <span className="field-label">7 日额度（credit）</span>
        <input className="input" inputMode="decimal" placeholder="不限" autoComplete="off" {...bind("window7d")} />
      </label>
      <label className="field key-limits-wide">
        <span className="field-label">模型白名单</span>
        <textarea className="input key-limits-text" rows={2} placeholder={"每行一个模型 ID；留空表示不限"} spellCheck={false} {...bind("models")} />
      </label>
      <label className="field">
        <span className="field-label">IP 白名单</span>
        <textarea className="input key-limits-text" rows={3} placeholder={"每行一个 IP 或 CIDR；留空表示不限"} spellCheck={false} {...bind("ipAllow")} />
      </label>
      <label className="field">
        <span className="field-label">IP 黑名单</span>
        <textarea className="input key-limits-text" rows={3} placeholder={"每行一个 IP 或 CIDR"} spellCheck={false} {...bind("ipBlock")} />
      </label>
      <p className="key-dialog-copy key-limits-wide">额度按已结算用量判断，不预留；5 小时、单日、7 日为滑动窗口。黑名单优先于白名单。</p>
    </div>
  );
}

function LimitsDialog({ item, onSaved, onDismiss }: {
  item: KeySummary;
  onSaved: (id: string, limits: KeyLimits) => void;
  onDismiss: () => void;
}) {
  const [draft, setDraft] = useState<LimitsDraft>(() => draftFromLimits(item.limits));
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (busy) return;
    const parsed = limitsPayload(draft);
    if ("error" in parsed) {
      setError(parsed.error);
      return;
    }
    setBusy(true);
    setError("");
    try {
      const result = await api<{ limits: KeyLimits }>(`${apiKeysPath}/${encodeURIComponent(item.id)}/limits`, {
        method: "PATCH",
        body: JSON.stringify(parsed.payload),
      });
      onSaved(item.id, result.limits);
      toastOk("使用限制已保存");
      onDismiss();
    } catch (issue) {
      setError(errorText(issue, "保存失败，请重试。"));
    } finally {
      setBusy(false);
    }
  }

  return (
    <KeyDialog title={`${item.name} · 使用限制`} onDismiss={onDismiss} busy={busy} wide>
      <form className="key-dialog-body key-form" onSubmit={(event) => void submit(event)}>
        <LimitsFields draft={draft} onChange={setDraft} disabled={busy} />
        {error ? <Notice tone="stop">{error}</Notice> : null}
        <footer className="key-dialog-actions">
          <button className="btn btn-ghost" type="button" onClick={onDismiss} disabled={busy}>取消</button>
          <button className="btn" type="submit" disabled={busy}>{busy ? "保存中…" : "保存限制"}</button>
        </footer>
      </form>
    </KeyDialog>
  );
}

function CreateKeyDialog({ onCreated, onDismiss }: {
  onCreated: (key: KeySummary) => void;
  onDismiss: () => void;
}) {
  const [name, setName] = useState("");
  const [expiry, setExpiry] = useState("90");
  const [limitsDraft, setLimitsDraft] = useState<LimitsDraft>(emptyLimitsDraft);
  const [created, setCreated] = useState<CreatedKey | null>(null);
  const [copyMessage, setCopyMessage] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const secretRef = useRef<HTMLInputElement>(null);
  const nameId = useId();
  const expiryId = useId();

  useEffect(() => {
    if (created) secretRef.current?.focus();
  }, [created]);

  async function copySecret(secret: string) {
    try {
      await navigator.clipboard.writeText(secret);
      setCopyMessage("密钥已复制。");
    } catch {
      secretRef.current?.focus();
      secretRef.current?.select();
      setCopyMessage("无法写入剪贴板。密钥已选中，可手动复制。");
    }
  }

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (busy) return;
    const trimmedName = name.trim();
    if (!trimmedName || Array.from(trimmedName).length > keyNameLimit) {
      setError(`请输入 1–${keyNameLimit} 个字符作为名称。`);
      return;
    }
    const limits = limitsPayload(limitsDraft);
    if ("error" in limits) {
      setError(limits.error);
      return;
    }
    setBusy(true);
    setError("");
    try {
      const result = await api<CreatedKey>(apiKeysPath, {
        method: "POST",
        body: JSON.stringify({ name: trimmedName, expiresInDays: expiry ? Number(expiry) : null, ...limits.payload }),
      });
      onCreated(result.key);
      setCreated(result);
    } catch (issue) {
      setError(errorText(issue, "创建失败，请重试。"));
    } finally {
      setBusy(false);
    }
  }

  return (
    <KeyDialog title={created ? "API 密钥已创建" : "创建 API 密钥"} onDismiss={onDismiss} busy={busy}>
      {created ? (
        <div className="key-dialog-body">
          <p className="key-dialog-copy">请复制并妥善保存「{created.key.name}」的完整密钥。关闭这个窗口后，列表只显示末尾字符。</p>
          <div className="key-secret">
            <input ref={secretRef} className="input key-secret-value" aria-label="完整 API 密钥" readOnly value={created.secret} onFocus={(event) => event.currentTarget.select()} autoComplete="off" spellCheck={false} />
            <button className="btn" type="button" onClick={() => void copySecret(created.secret)}>
              <Glyph icon={Clipboard} />复制密钥
            </button>
          </div>
          {copyMessage ? <p className="key-dialog-copy" role="status">{copyMessage}</p> : null}
          <footer className="key-dialog-actions">
            <button className="btn btn-ghost" type="button" onClick={onDismiss}>完成</button>
          </footer>
        </div>
      ) : (
        <form className="key-dialog-body key-form" onSubmit={(event) => void submit(event)}>
          <label className="field" htmlFor={nameId}>
            <span className="field-label">密钥名称</span>
            <input
              className="input"
              id={nameId}
              placeholder="例如，数据分析脚本"
              data-key-dialog-focus
              autoComplete="off"
              value={name}
              required
              disabled={busy}
              onChange={(event) => setName(event.currentTarget.value)}
            />
          </label>
          <label className="field" htmlFor={expiryId}>
            <span className="field-label">有效期</span>
            <select className="input" id={expiryId} value={expiry} disabled={busy} onChange={(event) => setExpiry(event.currentTarget.value)}>
              <option value="30">30 天</option>
              <option value="90">90 天</option>
              <option value="">永不过期</option>
            </select>
          </label>
          <details className="key-limits">
            <summary>使用限制（可选）</summary>
            <LimitsFields draft={limitsDraft} onChange={setLimitsDraft} disabled={busy} />
          </details>
          <p className="key-dialog-copy">此密钥的模型调用从你的个人余额结算。</p>
          {error ? <Notice tone="stop">{error}</Notice> : null}
          <footer className="key-dialog-actions">
            <button className="btn btn-ghost" type="button" onClick={onDismiss} disabled={busy}>取消</button>
            <button className="btn" type="submit" disabled={busy || !name.trim()}>{busy ? "创建中…" : "创建密钥"}</button>
          </footer>
        </form>
      )}
    </KeyDialog>
  );
}

function UsageDialog({ item, onDismiss }: { item: KeySummary; onDismiss: () => void }) {
  const [usage, setUsage] = useState<KeyUsage | null>(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");
  const [page, setPage] = useState({ cursor: null as string | null });
  const path = `${apiKeysPath}/${encodeURIComponent(item.id)}/usage`;

  useEffect(() => {
    const controller = new AbortController();
    const query = new URLSearchParams({ limit: "20" });
    if (page.cursor) query.set("cursor", page.cursor);
    void api<KeyUsage>(`${path}?${query}`, { signal: controller.signal })
      .then((result) => {
        if (controller.signal.aborted) return;
        setUsage((previous) => ({
          logs: page.cursor && previous ? [...previous.logs, ...result.logs] : result.logs,
          nextCursor: result.nextCursor,
        }));
      })
      .catch((issue: unknown) => {
        if (!controller.signal.aborted) setError(errorText(issue, "用量加载失败，请重试。"));
      })
      .finally(() => {
        if (!controller.signal.aborted) setLoading(false);
      });
    return () => controller.abort();
  }, [page, path]);

  function load(cursor: string | null) {
    setLoading(true);
    setError("");
    setPage({ cursor });
  }

  return (
    <KeyDialog title={`${item.name} · 调用明细`} onDismiss={onDismiss} wide>
      <div className="key-dialog-body" aria-busy={loading}>
        <p className="key-detail-hint"><code>{item.hint}</code><span>时间按上海时区显示</span></p>
        {usage?.logs.length ? (
          <div className="table-scroll" role="region" aria-label="密钥调用明细表" tabIndex={0}>
            <table className="table key-usage-table">
              <thead>
                <tr>
                  <th scope="col">请求时间</th><th scope="col">模型 / 请求 ID</th><th scope="col">状态</th>
                  <th scope="col" className="num">输入</th><th scope="col" className="num">输出</th><th scope="col" className="num">实扣积分</th>
                </tr>
              </thead>
              <tbody>
                {usage.logs.map((log) => (
                  <tr key={log.id}>
                    <td><time dateTime={log.requestedAt}>{timeLabel(log.requestedAt)}</time></td>
                    <td><strong>{log.modelId}</strong><code className="key-request-id">{log.requestId}</code></td>
                    <td>
                      {log.status === "ok" ? <Chip tone="ok">成功</Chip>
                        : log.status === "aborted" ? <Chip tone="hot">中断</Chip>
                        : <Chip tone="stop">失败</Chip>}
                    </td>
                    <td className="num">{numberFormat.format(log.inputTokens)}</td>
                    <td className="num">{numberFormat.format(log.outputTokens)}</td>
                    <td className="num">{creditsLabel(log.credits)}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        ) : null}
        {loading && !usage ? <p className="key-empty" role="status">正在加载调用明细…</p> : null}
        {usage && !usage.logs.length ? <p className="key-empty">还没有调用记录。</p> : null}
        {error ? <Notice tone="stop">{error}</Notice> : null}
        <footer className="key-dialog-actions">
          {error ? <button className="btn btn-ghost" type="button" onClick={() => load(page.cursor)}>重试</button>
            : usage?.nextCursor ? (
              <button className="btn btn-ghost" type="button" disabled={loading} onClick={() => load(usage.nextCursor)}>
                {loading ? "加载中…" : "加载更多"}
              </button>
            ) : null}
          <button className="btn btn-ghost" type="button" onClick={onDismiss}>关闭</button>
        </footer>
      </div>
    </KeyDialog>
  );
}

const gatewayExamples = [
  { label: "可用模型", method: "GET", path: "/models" },
  {
    label: "Chat Completions", method: "POST", path: "/chat/completions",
    body: { model: "MODEL_ID", messages: [{ role: "user", content: "你好" }] },
  },
  {
    label: "Responses", method: "POST", path: "/responses",
    body: { model: "MODEL_ID", input: "你好" },
  },
  { label: "余额与限制", method: "GET", path: "/account" },
];

// Codex 通过 Responses 协议接入；个人密钥不开放 Anthropic Messages 与 Gemini 协议，故这里不提供 Claude Code / Gemini CLI 配置。
function codexConfig(baseUrl: string) {
  return [
    "# ~/.codex/config.toml",
    'model_provider = "mendao"',
    'model = "MODEL_ID"',
    "",
    "[model_providers.mendao]",
    'name = "Mendao"',
    'base_url = "' + (baseUrl || "https://YOUR_GATEWAY_HOST/v1") + '"',
    'env_key = "MENDAO_API_KEY"',
    'wire_api = "responses"',
  ].join("\n");
}

function Quickstart({ baseUrl }: { baseUrl: string }) {
  const [example, setExample] = useState(gatewayExamples[0]);
  const command = [
    'curl "$MENDAO_BASE_URL' + example.path + '"',
    '-H "Authorization: Bearer $MENDAO_API_KEY"',
    ...(example.body ? [
      '-H "Content-Type: application/json"',
      "--data-raw '" + JSON.stringify(example.body) + "'",
    ] : []),
  ].join(" \\\n  ");
  return (
    <aside className="pane key-connect" aria-labelledby="key-connect-title">
      <div className="pane-h">
        <h2 id="key-connect-title"><Glyph icon={Terminal} />快速接入</h2>
      </div>
      <div className="pane-b key-connect-body">
        <div className="key-base">
          <span>网关 Base URL</span>
          {baseUrl ? (
            <div className="key-base-value">
              <code>{baseUrl}</code>
              <button className="btn btn-ghost btn-sm key-icon-button" type="button" aria-label="复制 Base URL" onClick={() => void copy(baseUrl, "Base URL")}>
                <Glyph icon={Clipboard} />
              </button>
            </div>
          ) : <p className="key-connect-note">网关地址暂未配置。配置后即可在此复制。</p>}
        </div>
        <p className="key-connect-note">在终端将 <code>MENDAO_BASE_URL</code> 设为网关地址，将 <code>MENDAO_API_KEY</code> 设为刚创建的密钥。</p>
        <div className="key-examples" role="group" aria-label="接入示例">
          {gatewayExamples.map((option) => (
            <button
              key={option.path}
              className="btn btn-ghost btn-sm"
              type="button"
              aria-pressed={option === example}
              onClick={() => setExample(option)}
            >
              {option.label}
            </button>
          ))}
        </div>
        <div className="key-command">
          <div className="key-command-head">
            <span>{example.method} {example.path}</span>
            <button className="btn btn-ghost btn-sm" type="button" onClick={() => void copy(command, "命令")}>
              <Glyph icon={Clipboard} size={14} />复制
            </button>
          </div>
          <pre tabIndex={0} aria-label={example.label + "的 cURL 命令"}><code>{command}</code></pre>
        </div>
        <p className="key-connect-note">先查询可用模型，用返回的 <code>id</code> 替换 <code>MODEL_ID</code>，再按 <code>supported_endpoints</code> 选择接口。</p>
        <p className="key-connect-note">使用 OpenAI SDK 时，将同一地址传给 <code>base_url</code>。<code>GET /account</code> 返回密钥的余额、用量与限制。</p>
        <div className="key-command">
          <div className="key-command-head">
            <span>Codex 配置</span>
            <button className="btn btn-ghost btn-sm" type="button" onClick={() => void copy(codexConfig(baseUrl), "Codex 配置")}>
              <Glyph icon={Clipboard} size={14} />复制
            </button>
          </div>
          <pre tabIndex={0} aria-label="Codex 配置文件"><code>{codexConfig(baseUrl)}</code></pre>
        </div>
        <p className="key-connect-note">将 <code>MENDAO_API_KEY</code> 设为密钥后启动 Codex。Claude Code 与 Gemini CLI 使用的协议暂不对个人密钥开放。</p>
      </div>
    </aside>
  );
}

export function ApiKeysPage() {
  const [data, setData] = useState<KeysData | null>(null);
  const [loadVersion, setLoadVersion] = useState(0);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");
  const [creating, setCreating] = useState(false);
  const [selected, setSelected] = useState<KeySummary | null>(null);
  const [limiting, setLimiting] = useState<KeySummary | null>(null);
  const [revoking, setRevoking] = useState(false);
  const now = Date.now();

  useEffect(() => {
    const controller = new AbortController();
    void api<KeysData>(apiKeysPath, { signal: controller.signal })
      .then((result) => {
        if (!controller.signal.aborted) setData(result);
      })
      .catch((issue: unknown) => {
        if (!controller.signal.aborted) setError(errorText(issue, "密钥加载失败，请重试。"));
      })
      .finally(() => {
        if (!controller.signal.aborted) setLoading(false);
      });
    return () => controller.abort();
  }, [loadVersion]);

  function refresh() {
    setLoading(true);
    setError("");
    setLoadVersion((version) => version + 1);
  }

  async function revoke(item: KeySummary) {
    if (revoking) return;
    setRevoking(true);
    try {
      const result = await confirmDialog({
        title: `吊销「${item.name}」？`,
        message: "吊销后，此密钥将立即停止接受新请求。历史调用记录仍可查看。",
        confirmText: "吊销密钥",
        danger: true,
      });
      if (!result.confirmed) return;
      await api(`${apiKeysPath}/${encodeURIComponent(item.id)}/revoke`, { method: "POST" });
      const revokedAt = new Date().toISOString();
      setData((previous) => previous && ({
        ...previous,
        keys: previous.keys.map((key) => key.id === item.id ? { ...key, revokedAt } : key),
      }));
      toastOk("密钥已吊销");
      refresh();
    } catch (issue) {
      toastErr(errorText(issue, "吊销失败，请重试。"), "密钥未吊销");
    } finally {
      setRevoking(false);
    }
  }

  const keys = data?.keys ?? [];
  const active = keys.filter((key) => keyStatus(key, now) === "active").length;
  const requests = keys.reduce((total, key) => total + key.requestCount, 0);

  return (
    <div className="api-keys">
      <header className="page-head key-page-head">
        <div>
          <PageTitle icon={KeyRound}>API 密钥</PageTitle>
          <p className="key-page-description">为脚本和应用签发密钥，调用门道模型网关。费用从个人余额扣除。</p>
        </div>
        <button className="btn" type="button" onClick={() => setCreating(true)} disabled={!data || loading || revoking}>
          <Glyph icon={Plus} />创建密钥
        </button>
      </header>

      <div className="key-layout">
        <section className="pane key-inventory" aria-labelledby="key-inventory-title" aria-busy={loading}>
          <div className="pane-h">
            <h2 id="key-inventory-title">我的密钥</h2>
            <button className="btn btn-ghost btn-sm" type="button" onClick={refresh} disabled={loading || revoking}>
              <Glyph icon={RefreshCw} size={14} />刷新
            </button>
          </div>
          {data ? (
            <dl className="key-meters">
              <div><dt>有效密钥</dt><dd>{numberFormat.format(active)}</dd></div>
              <div><dt>密钥总数</dt><dd>{numberFormat.format(keys.length)}</dd></div>
              <div><dt>累计请求</dt><dd>{numberFormat.format(requests)}</dd></div>
            </dl>
          ) : null}
          {error ? <div className="key-inventory-error"><Notice tone="stop">{error}</Notice></div> : null}
          {!data && loading ? <p className="key-empty" role="status">正在加载 API 密钥…</p> : null}
          {data && keys.length === 0 ? (
            <div className="key-empty key-inventory-empty">
              <Glyph icon={KeyRound} size={25} />
              <p>还没有 API 密钥。</p>
              <p>创建第一枚密钥，开始从脚本调用模型。</p>
            </div>
          ) : null}
          {keys.length > 0 ? (
            <ul className="key-list">
              {keys.map((item) => {
                const state = keyStatus(item, now);
                return (
                  <li className="key-row" key={item.id}>
                    <div className="key-row-identity">
                      <strong>{item.name}</strong>
                      <code>{item.hint}</code>
                    </div>
                    <div className="key-row-status">
                      {state === "active" ? <Chip tone="ok">有效</Chip>
                        : state === "expired" ? <Chip tone="hot">已过期</Chip>
                        : <Chip tone="mute">已吊销</Chip>}
                    </div>
                    <dl className="key-row-data">
                      <div><dt>创建于</dt><dd><time dateTime={item.createdAt}>{timeLabel(item.createdAt)}</time></dd></div>
                      <div><dt>最近使用</dt><dd>{item.lastUsedAt ? <time dateTime={item.lastUsedAt}>{timeLabel(item.lastUsedAt)}</time> : "未使用"}</dd></div>
                      <div><dt>有效期至</dt><dd>{item.expiresAt ? <time dateTime={item.expiresAt}>{timeLabel(item.expiresAt)}</time> : "永不过期"}</dd></div>
                      <div><dt>请求次数</dt><dd>{numberFormat.format(item.requestCount)}</dd></div>
                      <div><dt>实扣积分</dt><dd>{creditsLabel(item.usedCredits)}</dd></div>
                      <div className="key-row-limits"><dt>使用限制</dt><dd>{limitSummary(item.limits)}</dd></div>
                    </dl>
                    <div className="key-row-actions">
                      {state === "active" ? (
                        <button className="btn btn-ghost btn-sm" type="button" aria-label={`编辑 ${item.name} 的使用限制`} onClick={() => setLimiting(item)} disabled={loading || revoking}>限制</button>
                      ) : null}
                      {state === "active" ? (
                        <button className="btn btn-ghost btn-sm key-revoke" type="button" aria-label={`吊销 ${item.name}`} onClick={() => void revoke(item)} disabled={loading || revoking}>吊销</button>
                      ) : null}
                      <button className="btn btn-ghost btn-sm" type="button" aria-label={`查看 ${item.name} 的用量`} onClick={() => setSelected(item)}>调用明细</button>
                    </div>
                  </li>
                );
              })}
            </ul>
          ) : null}
        </section>
        {data ? <Quickstart baseUrl={data.baseUrl} /> : null}
      </div>
      {creating ? (
        <CreateKeyDialog
          onCreated={(key) => setData((previous) => previous && ({ ...previous, keys: [key, ...previous.keys] }))}
          onDismiss={() => setCreating(false)}
        />
      ) : null}
      {selected ? <UsageDialog item={selected} onDismiss={() => setSelected(null)} /> : null}
      {limiting ? (
        <LimitsDialog
          item={limiting}
          onSaved={(id, limits) => setData((previous) => previous && ({
            ...previous,
            keys: previous.keys.map((key) => key.id === id ? { ...key, limits } : key),
          }))}
          onDismiss={() => setLimiting(null)}
        />
      ) : null}
    </div>
  );
}
