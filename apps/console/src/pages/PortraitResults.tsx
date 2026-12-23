import { useEffect, useRef, useState } from "react";
import { ContactRound } from "lucide-react";
import { api } from "../api.js";
import { Glyph } from "../components/Icon.js";
import { Select } from "../components/Select.js";
import { Chip, Notice } from "../components/StatusChip.js";
import type { Library, Portrait, Usage } from "../portraits.js";
import { formatShanghaiTime } from "../time.js";

const statuses: Record<string, string> = { Active: "可用", Failed: "处理失败", Processing: "处理中", Unknown: "未知" };
const tasks: Record<string, string> = {
  queued: "排队中", running: "生成中", failed: "失败", completed: "已完成", succeeded: "已完成",
  cancelled: "已取消", canceled: "已取消", reconciliation_required: "待核对", generating: "生成中",
};
type Result = { items: (Portrait | Usage)[]; page: number; pageSize: number; total: number };

function Photo({ item }: { item: Portrait }) {
  const [failed, setFailed] = useState("");
  return <article className="portrait-item">
    <div className="portrait-image">
      {item.preview && item.preview !== failed
        ? <img referrerPolicy="no-referrer" loading="lazy" src={item.preview} alt={item.name} onError={() => setFailed(item.preview ?? "")} />
        : <span><Glyph icon={ContactRound} size={27} />暂无预览</span>}
      <Chip tone={item.status === "Active" ? "ok" : item.status === "Failed" ? "stop" : "info"}>{statuses[item.status] ?? "未知"}</Chip>
    </div>
    <strong>{item.name}</strong>
    <span className="readout">{item.group}</span>
  </article>;
}
function Task({ item, state }: { item: Usage; state: Library }) {
  return <article className="portrait-task">
    <div><strong>{item.name || "角色 " + item.key.slice(0, 8)}</strong><small>{item.group}</small></div>
    <div>{state.teams.find((team) => team.id === item.teamId)?.name ?? item.teamId}<small>{item.entry === "batch" ? "批量视频" : "画布"} · {state.models.find((v) => v.id === item.modelId)?.name ?? item.modelId}</small></div>
    <div className="readout">{item.id}{item.requestId && <small>操作号 {item.requestId}</small>}</div>
    <div>{tasks[item.status] ?? item.status}<small>{formatShanghaiTime(item.createdAt)}</small></div>
  </article>;
}

export function PortraitResults({ state, panel, revision, refreshStatus, grant }: {
  state: Library; panel: "catalog" | "usage"; revision: number;
  refreshStatus: () => Promise<void>; grant: () => void;
}) {
  const catalog = panel === "catalog";
  const [input, setInput] = useState("");
  const [scope, setScope] = useState("");
  const [status, setStatus] = useState("");
  const [page, setPage] = useState(1);
  const [result, setResult] = useState<Result>();
  const [error, setError] = useState("");
  const [retry, setRetry] = useState(0);
  const refresh = useRef(refreshStatus);
  useEffect(() => { refresh.current = refreshStatus; }, [refreshStatus]);
  const syncVersion = catalog ? state.lastSuccess : "";
  const blocked = catalog && !!state.syncError;
  useEffect(() => {
    setResult(undefined);
    setError("");
    if (blocked) return;
    const abort = new AbortController();
    const params = new URLSearchParams({ q: input.trim(), page: String(page) });
    if (scope) params.set(catalog ? "groupId" : "teamId", scope);
    if (status) params.set("status", status);
    const request = async () => {
      try {
        const data = await api<Result>("/media/portraits/" + panel + "?" + params, { signal: abort.signal });
        if (!abort.signal.aborted) setResult(data);
        if (catalog && !syncVersion && !abort.signal.aborted) await refresh.current();
      } catch (err) {
        if (!abort.signal.aborted) {
          setError(err instanceof Error ? err.message : "读取失败，请重试。");
          if (catalog) void refresh.current().catch(() => undefined);
        }
      }
    };
    void request();
    return () => abort.abort();
  }, [panel, catalog, page, scope, input, status, revision, retry, syncVersion, blocked]);

  const filter = catalog ? state.groups : state.teams;
  const pages = result ? Math.ceil(result.total / result.pageSize) : 0;
  return <>
    {catalog && !state.grants.length && <div className="portrait-guide"><span>当前仅系统管理员可见。授权后，团队成员就能在画布和批量视频中选择主演。</span><button className="btn btn-sm" onClick={grant}>去授权</button></div>}
    <section className="pane">
      <div className="pane-h portrait-filters">
        <input className="input" aria-label="搜索" type="search" placeholder={catalog ? "搜索角色或分组" : "搜索角色、任务号或操作号"} value={input} onChange={(e) => { setInput(e.target.value); setPage(1); }} />
        <Select ariaLabel={catalog ? "筛选分组" : "筛选团队"} options={[{ label: catalog ? "全部分组" : "全部团队", value: "" }, ...filter.map((i) => ({ value: i.id, label: i.name }))]} value={scope} onChange={(v) => { setScope(v); setPage(1); }} />
        {catalog ? <Select ariaLabel="素材状态" options={[{ value: "", label: "全部状态" }, ...Object.entries(statuses).map(([value, label]) => ({ value, label }))]} value={status} onChange={(v) => { setStatus(v); setPage(1); }} />
          : <button className="btn btn-ghost" onClick={() => setRetry((n) => n + 1)}>刷新记录</button>}
        {result && <span className="readout">共 {result.total} {catalog ? "张" : "条"}</span>}
      </div>
      <div className="pane-b">
        {blocked ? <p>目录暂不可用，请点击「立即同步」重试。</p> : error ? <Notice tone="stop">{error}<button className="btn btn-ghost btn-sm" onClick={() => setRetry((n) => n + 1)}>重试</button></Notice>
          : !result ? <p role="status">正在读取…</p> : !result.items.length ? <p>{input || scope || status ? "没有符合条件的记录。" : catalog ? "当前项目还没有虚拟人像。在方舟的虚拟人像组中上传后，点「立即同步」。" : "尚无使用私域人像的视频任务。"}</p>
          : <div className={catalog ? "portrait-grid" : "portrait-tasks"}>
            {result.items.map((item, index) => "entry" in item ? <Task item={item} state={state} key={item.teamId + item.id} /> : <Photo item={item} key={item.groupId + index} />)}
          </div>}
        {result && pages > 1 && <div className="portrait-actions portrait-pager">
          <button className="btn btn-ghost btn-sm" disabled={result.page <= 1} onClick={() => setPage(result.page - 1)}>上一页</button>
          <span className="readout">{result.page} / {pages}</span>
          <button className="btn btn-ghost btn-sm" disabled={result.page >= pages} onClick={() => setPage(result.page + 1)}>下一页</button>
        </div>}
      </div>
    </section>
  </>;
}
