import { useCallback, useEffect, useRef, useState } from "react";
import { ContactRound, Images, KeyRound, ListChecks, Plus, RefreshCw, Users, X } from "lucide-react";
import { api, type ApiError } from "../api.js";
import { useAuth } from "../auth.js";
import { confirmDialog, toastOk } from "../components/Feedback.js";
import { Glyph, PageTitle } from "../components/Icon.js";
import { Select } from "../components/Select.js";
import { Chip, Notice } from "../components/StatusChip.js";
import { formatShanghaiTime } from "../time.js";
import { connectionPayload, grantError, toggleId, type Connection, type Grant, type Library, type Option } from "../portraits.js";
import { PortraitResults } from "./PortraitResults.js";
import "./portraits.css";

const base = "/media/portraits";
const tabs = [
  ["catalog", "人像目录", Images],
  ["grants", "团队授权", Users],
  ["usage", "使用记录", ListChecks],
  ["connection", "方舟连接", KeyRound],
] as const;
type Panel = typeof tabs[number][0];
const blank: Connection = { project: "default", providerId: "", accessKey: "", secretKey: "" };
const options = (items: Option[]) => items.map(({ id, name }) => ({ value: id, label: name }));
const reason = (error: unknown) => error instanceof Error ? error.message : "操作失败，请重试。";

export default function PortraitsPage() {
  const { canManagePlatform } = useAuth();
  const [state, setState] = useState<Library>();
  const [panel, setPanel] = useState<Panel>("catalog");
  const [source, setSource] = useState(blank);
  const [grants, setGrants] = useState<Grant[]>([]);
  const [busy, setBusy] = useState("");
  const [error, setError] = useState("");
  const [conflict, setConflict] = useState(false);
  const [tested, setTested] = useState("");
  const [revision, setRevision] = useState(0);
  const pending = useRef(false);
  const read = useRef(0);

  const load = useCallback(async (first = false) => {
    const seq = ++read.current;
    const result = await api<Library>(base);
    if (seq !== read.current) return;
    setGrants(result.grants);
    setSource({ ...blank, project: result.project || "default", providerId: result.providerId || (result.providers.length === 1 ? result.providers[0].id : "") });
    setConflict(false);
    setTested("");
    setError("");
    if (!result.configured) setPanel("connection");
    else if (first) setPanel("catalog");
    setState(result);
  }, []);
  useEffect(() => {
    if (!canManagePlatform) return;
    let alive = true;
    void load(true).catch((err) => { if (alive) setError(reason(err)); });
    return () => { alive = false; read.current++; };
  }, [canManagePlatform, load]);

  const refreshStatus = useCallback(async () => {
    if (pending.current || !state || conflict) return;
    const seq = ++read.current;
    const next = await api<Library>(base);
    if (seq !== read.current || pending.current) return;
    if (next.version !== state.version) {
      setConflict(true);
      return;
    }
    if (state.environment) {
      setGrants((draft) => JSON.stringify(draft) === JSON.stringify(state.grants) ? next.grants : draft);
    }
    setState(next);
  }, [state, conflict]);
  useEffect(() => {
    if (!state?.configured || conflict) return;
    const timer = window.setInterval(() => {
      if (!document.hidden) void refreshStatus().catch((err) => setError(reason(err)));
    }, 60000);
    return () => window.clearInterval(timer);
  }, [refreshStatus, state?.configured, conflict]);

  async function run(action: string, fn: () => Promise<void>) {
    if (pending.current) return;
    pending.current = true;
    read.current++;
    setBusy(action);
    setError("");
    try {
      await fn();
    } catch (err) {
      if ((err as ApiError)?.code === 409) setConflict(true);
      else setError(reason(err));
    } finally {
      setBusy("");
      pending.current = false;
    }
  }
  if (!canManagePlatform) return <Notice tone="stop">虚拟人像库仅限系统管理员管理。</Notice>;
  const reload = <button className="btn btn-ghost btn-sm" disabled={!!busy} onClick={() => void run("load", () => load())}>重新加载</button>;
  if (!state) return error ? <><Notice tone="stop">{error}</Notice>{reload}</> : <Notice>正在读取人像库…</Notice>;

  const payload = connectionPayload(state, source);
  const sync = () => run("sync", async () => {
    try {
      await api(base + "/sync", { method: "POST" });
      toastOk("方舟人像目录已更新");
    } finally {
      await refreshAfterSync();
    }
  });
  async function refreshAfterSync() {
    const next = await api<Library>(base);
    if (next.version !== state?.version) { setConflict(true); return; }
    if (state.environment && JSON.stringify(state.grants) === JSON.stringify(grants)) setGrants(next.grants);
    setState(next);
    setRevision((v) => v + 1);
  }
  const test = () => run("test", async () => {
    setTested("");
    const result = await api<{ groups: number; active: number; total: number }>(base + "/test", { method: "POST", body: JSON.stringify(payload) });
    setTested(`连接成功，读取到 ${result.groups} 个分组、${result.total} 张人像，${result.active} 张可用。`);
  });
  const save = (access: boolean) => run("save", async () => {
    if (access && dirtySource && !(await confirmDialog({
      title: "按已保存的方舟连接授权？", message: "方舟连接有未保存的修改。继续会清空这些输入，并按当前已连接的项目保存团队授权。", confirmText: "保存授权",
    })).confirmed) return;
    const body = access ? { project: state.project, providerId: state.providerId, version: state.version, grants } : payload;
    const clearsAccess = state.grants.length > 0 && !body.grants.length;
    if (!access && clearsAccess && !(await confirmDialog({
      title: "更换连接并移除原授权？", message: "更换项目、渠道或密钥后，需要为各团队重新选择分组和模型。", danger: true, confirmText: "更换连接",
    })).confirmed) return;
    if (!access && !clearsAccess && JSON.stringify(grants) !== JSON.stringify(state.grants) && !(await confirmDialog({
      title: "放弃未保存的团队授权？", message: "保存方舟连接会重新读取已生效的授权。", confirmText: "继续保存", danger: true,
    })).confirmed) return;
    await api(base, { method: "PUT", body: JSON.stringify(body) });
    setSource(blank);
    toastOk(access ? "团队授权已更新" : "方舟连接已保存");
    // 先同步再打开目录，避免首次装载和强制同步同时拉取方舟全量分页。
    let syncFailure = "";
    if (!access) {
      try {
        await api(base + "/sync", { method: "POST" });
      } catch (err) {
        syncFailure = reason(err);
      }
    }
    await load();
    if (!access) setPanel("catalog");
    if (syncFailure) setError(syncFailure);
  });
  const disconnect = () => run("disconnect", async () => {
    const result = await confirmDialog({ title: "断开方舟人像库？", message: "将清除平台保存的密钥和全部团队授权。方舟素材和历史任务会保留。", danger: true, confirmText: "断开连接" });
    if (!result.confirmed) return;
    await api(base, { method: "DELETE", body: JSON.stringify({ version: state.version }) });
    await load();
    toastOk("人像库已断开");
  });
  const locked = !!busy || conflict;
  const validKeys = (payload.accessKey && payload.secretKey) || (state.configured && !payload.accessKey && !payload.secretKey);
  const validSource = !!payload.project && !!validKeys;
  const issue = grantError(grants);
  const changeSource = (patch: Partial<Connection>) => { setSource({ ...source, ...patch }); setTested(""); };
  const configured = state.configured;
  const dirtyAccess = JSON.stringify(state.grants) !== JSON.stringify(grants);
  const dirtySource = source.accessKey.trim() || source.secretKey.trim() || (configured && (source.providerId !== state.providerId || source.project !== state.project));
  return (
    <div className="portraits">
      <header className="page-head">
        <div><p className="eyebrow">接入 / 火山方舟 · 北京</p><PageTitle icon={ContactRound}>虚拟人像库</PageTitle></div>
        {configured && <button className="btn btn-ghost" disabled={locked} onClick={() => void sync()}><Glyph icon={RefreshCw} size={14} />{busy === "sync" ? "同步中…" : "立即同步"}</button>}
      </header>
      {configured && <section className="portrait-metrics" aria-label="同步概况">
        <div><span>方舟项目</span><strong>{state.project}</strong></div>
        <div><span>可用 / 全部人像</span><strong>{state.syncError ? "—" : `${state.active} / ${state.total}`}</strong></div>
        <div><span>授权团队</span><strong>{state.grants.length}</strong></div>
        <div><span>最近成功同步 · 每分钟更新</span><strong>{state.lastSuccess ? formatShanghaiTime(state.lastSuccess) : "等待首次同步"}</strong></div>
      </section>}
      <nav className="portrait-tabs" aria-label="人像库管理">
        {tabs.map(([id, label, icon]) => <button key={id} aria-pressed={id === panel} disabled={!!busy || !configured && (id === "catalog" || id === "grants")} onClick={() => { setPanel(id); setError(""); }}>
          <Glyph icon={icon} size={15} />{label}
          {((id === "grants" && dirtyAccess) || (id === "connection" && dirtySource)) && <i className="portrait-dirty" title="未保存" aria-hidden="true" />}
        </button>)}
      </nav>
      {conflict && <Notice tone="stop">其他管理员已修改配置。重新加载会丢弃当前草稿。{reload}</Notice>}
      {state.syncError && <Notice tone="stop" k="同步失败">{state.syncError}</Notice>}
      {error && error !== state.syncError && <Notice tone="stop">{error}</Notice>}
      {state.environment && <Notice>当前沿用环境变量。首次保存后，团队只能使用已勾选的分组与模型，新增分组需单独授权。</Notice>}
      {!state.canSave && <Notice tone="stop">请先为平台配置加密密钥，再保存人像库设置。</Notice>}
      {panel === "connection" && <section className="pane">
        <div className="pane-h"><h2>连接私域虚拟人像库</h2><Chip tone={configured ? "ok" : "mute"}>{configured ? "已配置" : "未配置"}</Chip></div>
        <div className="pane-b portrait-flow">
          <p>在方舟创建分组并上传虚拟人像。保存连接后，门道会自动同步，团队成员可在画布和批量视频中直接选角。</p>
          <div className="portrait-fields">
            <label className="field"><span className="field-label">方舟项目名</span><input className="input" disabled={locked} value={source.project} onChange={(e) => changeSource({ project: e.target.value })} /></label>
            <div className="field"><span className="field-label">同项目推理渠道</span><Select ariaLabel="同项目推理渠道" disabled={locked} value={source.providerId} options={[{ label: "选择方舟官方直连渠道", value: "" }, ...options(state.providers)]} onChange={(providerId) => changeSource({ providerId })} /></div>
            {(["accessKey", "secretKey"] as const).map((key) => <label key={key} className="field">
              <span className="field-label">{key === "accessKey" ? "Access Key ID" : "Secret Access Key"}</span>
              <input type="password" autoComplete="new-password" disabled={locked} className="input" placeholder={configured ? "留空沿用已保存的密钥" : "输入只读 IAM 密钥"} value={source[key]} onChange={(e) => changeSource({ [key]: e.target.value })} />
            </label>)}
          </div>
          {!state.providers.some((item) => item.id === source.providerId) && <Notice action={{ href: "#/providers", label: "管理供应商" }}>请选择已启用、已配置推理密钥的北京区方舟官方直连渠道。</Notice>}
          <p className="readout">只读身份需具备 ListAssetGroups 和 ListAssets 权限。测试连接只读取素材，不会提交视频。</p>
          {(!validKeys && (payload.accessKey || payload.secretKey)) && <Notice>请同时填写 Access Key ID 和 Secret Access Key。</Notice>}
          {tested && <Notice>{tested}</Notice>}
          <div className="portrait-actions">
            <button className="btn btn-ghost" disabled={locked || !validSource} onClick={() => void test()}>{busy === "test" ? "测试中…" : "测试连接"}</button>
            <button className="btn" disabled={locked || !state.canSave || !validSource || !state.providers.some((p) => p.id === source.providerId) || !!grantError(payload.grants)} onClick={() => void save(false)}>{busy === "save" ? "保存中…" : "保存并同步"}</button>
            {configured && <button className="btn btn-danger" disabled={locked} onClick={() => void disconnect()}>断开连接</button>}
          </div>
        </div>
      </section>}
      {panel === "grants" && <Grants state={state} grants={grants} update={setGrants} locked={locked} issue={issue} save={() => void save(true)} />}
      {(panel === "catalog" || panel === "usage") && !conflict && <PortraitResults key={panel + state.version} panel={panel} state={state} revision={revision} refreshStatus={refreshStatus} grant={() => setPanel("grants")} />}
    </div>
  );
}

function Grants({ state, grants, update, locked, issue, save }: {
  state: Library; grants: Grant[]; update: (next: Grant[]) => void; locked: boolean; issue: string; save: () => void;
}) {
  const [teamId, setTeamId] = useState("");
  const available = state.teams.filter((t) => !grants.some((g) => g.teamId === t.id));
  const models = state.models.filter((m) => m.providerId === state.providerId);
  return <section className="pane">
    <div className="pane-h"><h2>按团队分配分组和模型</h2><button className="btn" disabled={locked || !!issue || !state.canSave} onClick={save}>保存授权</button></div>
    <div className="pane-b portrait-flow">
      <p>授权后，团队可使用选中分组内所有可用人像，含后续新增图片。只有团队模型权限允许的型号可以生成视频。</p>
      <div className="portrait-actions">
        <Select ariaLabel="选择团队" value={teamId} disabled={locked || !available.length} options={[{ label: available.length ? "选择团队" : "没有更多团队", value: "" }, ...options(available)]} onChange={setTeamId} />
        <button className="btn btn-ghost" disabled={locked || !available.some((v) => v.id === teamId)} onClick={() => { update([...grants, { teamId, groupIds: [], modelIds: [] }]); setTeamId(""); }}><Glyph icon={Plus} size={14} />添加团队</button>
      </div>
      {!models.length && <Notice action={{ href: "#/media-models", label: "配置媒体模型" }}>该渠道暂无可用的 Seedance 2.0 或 2.5 全能参考模型，请检查型号与路由。</Notice>}
      {!state.groups.length && <Notice>暂未读到分组，请先在方舟创建虚拟人像组，再点「立即同步」。</Notice>}
      {!grants.length && <Notice>目前没有团队获授权。选择团队并添加后，勾选分组和模型。</Notice>}
      {grants.map((g) => <article className="portrait-grant" key={g.teamId}>
        <div className="portrait-actions"><h2>{state.teams.find((t) => t.id === g.teamId)?.name || g.teamId}</h2>
          <button className="btn btn-danger btn-sm" disabled={locked} onClick={() => update(grants.filter((item) => item !== g))}><Glyph icon={X} size={13} />移除团队</button></div>
        <div className="portrait-fields">
          {(["groupIds", "modelIds"] as const).map((key) => {
            const list = key === "groupIds" ? state.groups : models;
            const ids = new Set(list.map((item) => item.id));
            const missing = g[key].filter((id) => !ids.has(id));
            const counts = new Map<string, number>();
            for (const item of list) counts.set(item.name, (counts.get(item.name) ?? 0) + 1);
            return <fieldset key={key} disabled={locked}>
              <legend>{key === "groupIds" ? "人像分组" : "视频模型"} · 已选 {g[key].length}</legend>
              {[...list, ...missing.map((id) => ({ id, name: "当前不可用 · " + id }))].map(({ id, name }) => <label key={id}>
                <input type="checkbox" checked={g[key].includes(id)} onChange={() => update(grants.map((item) => item === g ? { ...item, [key]: toggleId(g[key], id) } : item))} />
                <span>{name}{(key === "modelIds" || (counts.get(name) ?? 0) > 1) && name !== id && !missing.includes(id) && <small>{id}</small>}</span>
              </label>)}
            </fieldset>;
          })}
        </div>
      </article>)}
      {issue && <Notice>{issue}</Notice>}
    </div>
  </section>;
}
