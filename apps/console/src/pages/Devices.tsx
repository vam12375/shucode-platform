import { useEffect, useRef, useState } from "react";
import { Smartphone } from "lucide-react";
import { api, sharedGet } from "../api.js";
import { useAuth } from "../auth.js";
import { confirmDialog, toastErr, toastOk } from "../components/Feedback.js";
import { PageTitle } from "../components/Icon.js";
import { Chip, Notice } from "../components/StatusChip.js";
import { formatShanghaiTime } from "../time.js";

interface DeviceRow {
  id: string;
  name: string;
  platform: string | null;
  hint: string;
  userEmail: string;
  createdAt: string;
  lastUsedAt: string | null;
  revokedAt: string | null;
}

interface DeviceSummary {
  total: number;
  active: number;
  recentlyActive: number;
}

interface DevicePage {
  devices: DeviceRow[];
  nextCursor: string | null;
}

export function DevicesPage() {
  const { teamId } = useAuth();
  const [page, setPage] = useState<(DevicePage & { cursors: string[] }) | null>(null);
  const [target, setTarget] = useState<string[]>([]);
  const [pageError, setPageError] = useState<string | null>(null);
  const [summary, setSummary] = useState<DeviceSummary | null>(null);
  const [summaryError, setSummaryError] = useState<string | null>(null);
  const [summaryRevision, setSummaryRevision] = useState(0);
  const [busy, setBusy] = useState(false);
  const request = useRef<AbortController | null>(null);
  const devices = page?.devices ?? [];
  const pageIndex = page?.cursors.length ?? 0;
  const loading = !pageError && page?.cursors !== target;

  // 只在翻页成功时提交页码和游标。失败保留当前页，重试仍指向原目标。
  useEffect(() => {
    const controller = new AbortController();
    request.current = controller;
    const { signal } = controller;
    const params = new URLSearchParams({ teamId, limit: "50" });
    const cursor = target.at(-1);
    if (cursor) params.set("cursor", cursor);
    setPageError(null);
    void api<DevicePage>(`/devices?${params}`, { signal }).then((data) => {
      if (!signal.aborted) setPage({ ...data, cursors: target });
    }).catch((failure) => {
      if (!signal.aborted) setPageError(failure instanceof Error ? failure.message : "设备清单加载失败");
    });
    return () => controller.abort();
  }, [teamId, target]);

  // 清单与统计各自完成、报错和重试，避免清单成功把统计失败提示清掉。
  useEffect(() => {
    const controller = new AbortController();
    const { signal } = controller;
    setSummaryError(null);
    setSummary(null);
    const read = summaryRevision === 0 ? sharedGet : api;
    void read<DeviceSummary>(`/devices/stats?teamId=${encodeURIComponent(teamId)}`, { signal }).then((data) => {
      if (!signal.aborted) setSummary(data);
    }).catch((failure) => {
      if (!signal.aborted) setSummaryError(failure instanceof Error ? failure.message : "设备统计加载失败");
    });
    return () => controller.abort();
  }, [teamId, summaryRevision]);

  const previousPage = (): void => {
    if (!loading && !busy && page && pageIndex > 0) setTarget(page.cursors.slice(0, -1));
  };

  const nextPage = (): void => {
    if (!loading && !busy && page?.nextCursor) setTarget([...page.cursors, page.nextCursor]);
  };

  const revoke = async (device: DeviceRow): Promise<void> => {
    const signal = request.current?.signal;
    if (!signal || signal.aborted || !page || busy || loading) return;
    const answer = await confirmDialog({
      k: "吊销设备",
      title: `吊销「${device.name}」的凭据？`,
      message: `吊销后该设备的网关请求立即 401，需重新走设备登录流方可恢复（${device.userEmail}）。`,
      confirmText: "吊销",
      danger: true,
    });
    if (!answer.confirmed || signal.aborted) return;
    setBusy(true);
    try {
      await api(`/devices/${device.id}/revoke`, { method: "POST" });
      // 团队切换会卸载旧页面。已提交的吊销不撤销，但不能再为旧团队发起刷新。
      if (signal.aborted) return;
      setPage(null);
      setTarget([...page.cursors]);
      setSummaryRevision((value) => value + 1);
      toastOk(`已吊销「${device.name}」的设备凭据`, "已吊销");
    } catch (revokeError) {
      toastErr(revokeError instanceof Error ? revokeError.message : "吊销失败", "吊销失败");
    } finally {
      setBusy(false);
    }
  };

  return (
    <div>
      <header className="page-head">
        <div>
          <p className="eyebrow">接入 / 凭据</p>
          <PageTitle icon={Smartphone}>设备凭据</PageTitle>
        </div>
        <span className="readout">
          {summary ? `${summary.active} 有效 · ${summary.total} 台` : summaryError ? "设备统计暂不可用" : "设备统计加载中…"}
        </span>
      </header>
      <p className="readout" style={{ margin: 0, marginBottom: 18 }}>
        每台登录设备持有独立凭据（共享团队额度、可单独吊销）。吊销后该设备的网关请求立即 401。
      </p>

      {summaryError ? (
        <Notice tone="stop" k="设备统计加载失败">
          {summaryError}
          <button type="button" className="btn btn-ghost btn-sm" disabled={busy} onClick={() => setSummaryRevision((value) => value + 1)}>重试统计</button>
        </Notice>
      ) : null}
      {pageError ? (
        <Notice tone="stop" k="设备清单加载失败">
          {pageError}
          <button type="button" className="btn btn-ghost btn-sm" disabled={busy} onClick={() => setTarget([...target])}>重试清单</button>
        </Notice>
      ) : null}

      <section className="pane">
        <div className="pane-h">
          <h2>设备清单</h2>
          <span className="readout">共享团队额度 · 独立凭据</span>
        </div>
        <div className="pane-b flush table-scroll">
          <table className="table">
            <thead>
              <tr>
                <th scope="col">设备</th>
                <th scope="col">账号</th>
                <th scope="col">后缀</th>
                <th scope="col" className="num">
                  最近使用
                </th>
                <th scope="col">状态</th>
                <th scope="col" aria-label="操作" />
              </tr>
            </thead>
            <tbody>
              {devices.map((device) => (
                <tr key={device.id}>
                  <td className="name">
                    {device.name}
                    {device.platform ? <span className="readout"> · {device.platform}</span> : null}
                  </td>
                  <td>{device.userEmail}</td>
                  <td className="num">…{device.hint}</td>
                  <td className="num">{device.lastUsedAt ? formatShanghaiTime(device.lastUsedAt) : "从未"}</td>
                  <td>{device.revokedAt ? <Chip tone="stop">已吊销</Chip> : <Chip tone="ok">有效</Chip>}</td>
                  <td>
                    <div className="form-row" style={{ justifyContent: "flex-end" }}>
                      {device.revokedAt ? null : (
                        <button
                          className="btn btn-danger btn-sm"
                          disabled={busy || loading}
                          onClick={() => void revoke(device)}
                        >
                          吊销
                        </button>
                      )}
                    </div>
                  </td>
                </tr>
              ))}
              {devices.length === 0 ? (
                <tr>
                  <td colSpan={6} className="readout">
                    {loading ? "设备加载中…" : pageError ? "无法读取设备清单。" : "还没有设备登录记录。"}
                  </td>
                </tr>
              ) : null}
            </tbody>
          </table>
        </div>
        <div className="pane-b" style={{ display: "flex", alignItems: "center", justifyContent: "space-between", gap: 12 }}>
          <span className="readout" aria-live="polite">{page ? `第 ${pageIndex + 1} 页 · 本页 ${devices.length} 条` : ""}{loading ? " 加载中…" : ""}</span>
          <div className="form-row">
            <button className="btn btn-ghost btn-sm" type="button" aria-label="上一页设备" disabled={loading || busy || pageIndex === 0} onClick={previousPage}>上一页</button>
            <button className="btn btn-ghost btn-sm" type="button" aria-label="下一页设备" disabled={loading || busy || !page?.nextCursor} onClick={nextPage}>下一页</button>
          </div>
        </div>
      </section>
    </div>
  );
}
