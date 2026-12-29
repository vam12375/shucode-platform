import {
  MICRO_CREDITS_PER_CREDIT,
  formatCreditsDisplay,
} from "@shucode-platform/contracts/credits";
import {
  useCallback,
  useEffect,
  useState,
  type FormEvent,
} from "react";
import { api } from "../api.js";
import { toastOk } from "../components/Feedback.js";
import { Select } from "../components/Select.js";
import { Chip, Notice } from "../components/StatusChip.js";
import {
  defaultReconciliationOutcome,
  hasAsyncImageReconciliation,
  isReconciliationOutcomeForStage,
  outputSecondsReconciliationProvider,
  usesTokonHappyWanVideoUsage,
  pendingMediaChargeMicro,
  reconciliationOptionsForStage,
  reconciliationValueLabel,
  reconciliationValuePlaceholder,
  requiresImageTaskResult,
  requiresImageUsageEvidence,
  type MediaReconciliationProject,
  type ReconciliationOutcome,
} from "../media-reconciliation.js";
import { formatShanghaiTime } from "../time.js";

interface PendingShot {
  imageTaskId?: string;
  audioRequestId?: string;
  audioDurationMs?: number;
  resultUrl?: string;
  status: string;
  stage?: string;
  error?: string;
  usagePending?: boolean;
  attempt?: number;
  pendingChargeMicro?: number;
  reservedMicro?: number;
  chargedMicro?: number;
}

interface PendingProject extends MediaReconciliationProject {
  narration?: { status: string; requestId: string };
  id: string;
  teamId: string;
  version: number;
  status: string;
  brief: {
    product: string;
    videoModel: string;
    imageModel?: string;
    resolution: string;
    duration: number;
  };
  shots: PendingShot[];
  updatedAt: string;
  quoteMicro: number;
}

interface PendingRow {
  project: PendingProject;
  index: number;
  shot: PendingShot;
}

function errorMessage(error: unknown): string {
  return error instanceof Error ? error.message : "操作失败";
}

function projectTitle(project: PendingProject): string {
  if (project.agentGeneration?.entry === "audio") return "独立音频";
  if (project.agentGeneration?.entry === "batch") return "批量成片";
  return project.brief.product;
}

function stageLabel(shot: PendingShot): string {
  if (shot.stage === "audio") return "Seed Audio";
  if (shot.usagePending) return "已交付 · 用量待核对";
  if (shot.error === "provider_usage_missing") return "用量待核对";
  const stage = shot.stage;
  if (stage === "narration") return "全片独白";
  if (stage === "video") return "视频提交";
  if (stage === "image") return "图片生成";
  return "提交结果未知";
}

function credits(micro?: number): string {
  if (typeof micro !== "number" || !Number.isFinite(micro)) return "—";
  return `${formatCreditsDisplay(micro / MICRO_CREDITS_PER_CREDIT)} credit`;
}

function pendingRowsOf(projects: PendingProject[]): PendingRow[] {
  return projects
    .flatMap((project) => {
      const rows = project.shots
        .map((shot, index) => ({ project, index, shot }))
        .filter((row) => row.shot.status === "reconciliation_required" || (row.shot.status === "succeeded" && row.shot.usagePending));
      // 配音事实属于整个制作单，仅派生一个核对项，不能伪造某个视频镜头的状态。
      if (project.narration && ["unknown", "submitting"].includes(project.narration.status)) {
        rows.push({ project, index: -1, shot: { status: "reconciliation_required", stage: "narration" } });
      }
      return rows;
    })
    .sort(
      (left, right) =>
        Date.parse(right.project.updatedAt) - Date.parse(left.project.updatedAt),
    );
}

function ReconcileDrawer({
  row,
  onClose,
  onDone,
}: {
  row: PendingRow;
  onClose: () => void;
  onDone: () => void;
}) {
  const asyncImage = hasAsyncImageReconciliation(row.project);
  const secondsProvider = outputSecondsReconciliationProvider(row.project);
  const usesOutputSeconds = Boolean(secondsProvider);
  const tokonHappyWanUsage = usesTokonHappyWanVideoUsage(row.project);
  const stage = row.shot.usagePending || ((usesOutputSeconds || tokonHappyWanUsage) && row.shot.error === "provider_usage_missing") ? "video_usage" : row.shot.stage;
  const needsImageUsage = stage === "image" && requiresImageUsageEvidence(row.project);
  const needsImageTask = stage === "image" && requiresImageTaskResult(row.project);
  const lockedTask = needsImageTask ? row.shot.imageTaskId : undefined;
  const [outcome, setOutcome] = useState<ReconciliationOutcome | "">(() =>
    needsImageUsage ? "" : defaultReconciliationOutcome(stage, asyncImage),
  );
  const [enteredValue, setValue] = useState("");
  const value = lockedTask || enteredValue;
  const [enteredUsage, setUsage] = useState("");
  const [enteredInputMilliseconds, setInputMilliseconds] = useState("");
  const [reason, setReason] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const { project, shot } = row;
  const generation = project.canvas ?? project.agentGeneration;
  const title = projectTitle(project);
  const narration = shot.stage === "narration";
  // 同步响应缺少请求 ID 时，已确认的时长或原件也是受理证据。换址不得覆盖原计量。
  const recordedMs = shot.audioDurationMs ?? 0;
  const acceptedAudio = stage === "audio" && Boolean(shot.audioRequestId || recordedMs > 0 || shot.resultUrl);
  const lockedDuration = stage === "audio" && Number.isSafeInteger(recordedMs) && recordedMs >= 1 && recordedMs <= 360000;
  const usage = lockedDuration ? String(recordedMs) : enteredUsage;
  // 失效的地址会被清除，补录时必须另给该请求的新原件地址。
  const canReuseAudioUrl = acceptedAudio && Boolean(shot.resultUrl?.trim());
  const itemLabel = stage === "audio" ? "Seed Audio" : narration ? "全片独白" : `镜头 ${row.index + 1}`;
  const stageOptions = reconciliationOptionsForStage(stage, asyncImage);
  const outcomeOptions = stageOptions.filter(({ value }) => {
    if (acceptedAudio) return value === "audio_result";
    if (needsImageUsage) return value === "not_accepted";
    // 多图任务按实际输出数结算。补录一条 URL 会丢掉其余输出，已有任务号也不能再按未受理关闭。
    if (needsImageTask) return value === "image_task" || !lockedTask && value === "not_accepted";
    return true;
  });
  const stageSupported = outcomeOptions.length > 0;

  useEffect(() => {
    const onKey = (event: KeyboardEvent): void => {
      if (event.key === "Escape" && !busy) onClose();
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [busy, onClose]);

  const submit = async (event: FormEvent): Promise<void> => {
    event.preventDefault();
    if (!isReconciliationOutcomeForStage(stage, outcome, asyncImage) || !outcomeOptions.some((option) => option.value === outcome)) {
      setError("任务阶段缺失或核对结果与阶段不匹配，无法提交。");
      return;
    }
    const usageValue = outcome === "video_usage" ? Number(usage) : 0;
    const inputMilliseconds = Number(enteredInputMilliseconds);
    if (outcome === "audio_result" && (!Number.isSafeInteger(Number(usage)) || Number(usage) < 1 || Number(usage) > 360000 || (!canReuseAudioUrl && !value.trim()))) {
      setError("请填写原始时长（1–360000 毫秒的整数），没有原件记录时还需提供 WAV 地址。");
      return;
    }
    if (!tokonHappyWanUsage && outcome === "video_usage" && (!Number.isSafeInteger(usageValue) || (usesOutputSeconds ? usageValue < 4 || usageValue > 30 : usageValue <= 0))) {
      setError(usesOutputSeconds ? "请填写供应商确认的实际输出秒数（4–30 的整数）。" : "请填写供应商确认的大于 0 的实际 token 数。");
      return;
    }
    if (tokonHappyWanUsage && outcome === "video_usage" &&
      (!enteredInputMilliseconds.trim() || !Number.isSafeInteger(inputMilliseconds) || inputMilliseconds < 0 || inputMilliseconds > 45_000 ||
        !Number.isSafeInteger(usageValue) || usageValue < 2_000 || usageValue > 45_000)) {
      setError("HappyWan 输入时长须为 0–45000 毫秒，输出时长须为 2000–45000 毫秒的整数。");
      return;
    }
    setBusy(true);
    setError("");
    try {
      await api(`/media/projects/${project.teamId}/${project.id}/reconcile`, {
        method: "POST",
        body: JSON.stringify({
          version: project.version,
          shot: row.index,
          outcome,
          value: outcome === "video_usage" || outcome === "narration_not_accepted" || outcome === "not_accepted" ? "" : value,
          tokens: usesOutputSeconds || tokonHappyWanUsage ? 0 : usageValue,
          ...(outcome === "audio_result" ? { audioDurationMs: Number(usage) } : {}),
          ...(tokonHappyWanUsage && outcome === "video_usage"
            ? { inputMilliseconds, outputMilliseconds: usageValue }
            : usesOutputSeconds && outcome === "video_usage" ? { outputSeconds: usageValue } : {}),
          reason,
        }),
      });
      toastOk(`已提交${itemLabel}的核对结果`, "已提交");
      onDone();
    } catch (submitError) {
      setError(errorMessage(submitError));
    } finally {
      setBusy(false);
    }
  };

  return (
    <>
      <div className="drawer-backdrop" onClick={onClose} aria-hidden="true" />
      <aside
        className="drawer"
        role="dialog"
        aria-modal="true"
        aria-labelledby="reconcile-title"
      >
        <header className="drawer-h">
          <div className="drawer-title">
            <Chip tone="hot">待核对</Chip>
            <h3 id="reconcile-title">核对{stage === "audio" ? " " : ""}{itemLabel}</h3>
            <p className="readout">
              {title} · {project.id}
            </p>
          </div>
          <div className="drawer-actions">
            <button
              className="btn btn-ghost btn-sm"
              type="button"
              disabled={busy}
              onClick={onClose}
            >
              关闭
            </button>
          </div>
        </header>

        <div className="drawer-b">
          <section className="drawer-sec">
            <h4 className="drawer-sec-title">制作单信息</h4>
            <p className="readout drawer-note">
              项目 <b>{title}</b> · 版本 <b>v{project.version}</b> · 阶段{" "}
              <b>{stageLabel(shot)}</b>
            </p>
            {!narration ? <p className="readout drawer-note">
              尝试 <b>{shot.attempt ?? 1}</b> 次 · 本阶段待结算{" "}
              <b>{stage === "video_usage" ? "待用量确认" : credits(pendingMediaChargeMicro(shot))}</b> · 制作单报价{" "}
              <b>{credits(project.quoteMicro)}</b> · {stage === "audio" ? "本次已扣" : "本镜头已扣"} <b>{credits(shot.chargedMicro ?? 0)}</b>
            </p> : <p className="readout drawer-note">配音请求 <b>{project.narration?.requestId}</b> · {project.brief.duration}s</p>}
            {stage === "audio" ? <p className="readout drawer-note">
              音频模型 <b>{generation?.modelId || "—"}</b> · WAV
            </p> : !narration ? <p className="readout drawer-note">
              {shot.stage === "image" ? "图片模型" : "视频模型"}{" "}
              <b>{generation?.modelId || (shot.stage === "image" ? project.brief.imageModel || "—" : project.brief.videoModel)}</b> · {generation?.resolution ?? project.brief.resolution} ·{" "}
              {generation?.duration ?? project.brief.duration}s
            </p> : null}
          </section>

          <form className="form-stack" onSubmit={(event) => void submit(event)}>
            <Notice>
              {stage === "video_usage" ? (tokonHappyWanUsage ? "请核实 Tokon HappyWan 确认的输入和输出实际时长（毫秒），没有输入视频时填写 0。平台按冻结费率结算后交付视频。" : secondsProvider ? `请核实 ${secondsProvider} 确认的实际输出秒数（4–30 秒）。平台按冻结费率结算后交付视频。` : "视频已交付。请按原任务核实实际 token 数，平台将按冻结费率结算一次。") : narration ? "请按配音请求 ID 核实供应商记录。补录的音频须对应同一完整脚本；平台验证后复用该音轨继续制作，不重新提交配音。配音是平台后期基础设施，本入口不新增客户扣费。" : "这是上游提交结果未知时的管理员异常恢复入口。本阶段尚未结算且不占余额；请先核实供应商记录。正常生成成功后由平台自动结算，普通用户无需核对，也不要重新发起生成。"}
            </Notice>
            {stage === "audio" ? (
              <Notice k="Seed Audio">
                {shot.audioRequestId ? "上游已受理，请核实请求 " + shot.audioRequestId + "。" : acceptedAudio ? "已有受理记录，请核实对应的供应商结果。" : "请向供应商核实是否已受理。"}
                {canReuseAudioUrl ? "原地址仍有效时可留空，失效时须填写新的 WAV 原件地址。" : "补录结果时，请填写新的 WAV 原件地址。"}
                按 usage.duration_ms 结算，请勿使用目标时长或成品时长。
              </Notice>
            ) : null}
            {needsImageTask ? (
              <Notice k="Nano Banana 3">
                {lockedTask ? "已记录任务号，核实后将继续查询原任务。" : "如供应商已受理，请补录原任务号。"}
                平台会读取全部结果并按实际交付张数结算。
              </Notice>
            ) : null}
            {needsImageUsage ? (
              <Notice k="Tokon 图片用量">
                结算需要供应商确认的输入张数、输出张数和逐张尺寸。仅在确认上游未受理时使用此处的零扣关闭。
              </Notice>
            ) : null}
            {!stageSupported ? (
              <Notice tone="stop" k="无法恢复">
                任务阶段缺失或不受支持，无法安全选择恢复结果或关闭请求身份。请先修复任务阶段记录。
              </Notice>
            ) : null}
            {error ? (
              <Notice tone="stop" k="提交失败">
                {error}
              </Notice>
            ) : null}

            <label className="field">
              <span className="field-label">供应商核实结果</span>
              <Select
                ariaLabel="供应商核实结果"
                value={outcome}
                onChange={(next) => setOutcome(next as ReconciliationOutcome)}
                options={outcomeOptions}
                disabled={!stageSupported}
              />
            </label>

            {outcome === "not_accepted" || outcome === "narration_not_accepted" ? (
              <Notice tone="stop">
                {narration ? "确认未受理会解除配音未知状态，允许用户显式重试；不会在此自动发起配音。请确保供应商确实没有受理本请求。" : "确认未受理会零扣关闭本次请求。请确保供应商后台确实没有对应的受理记录。"}
              </Notice>
            ) : outcome === "video_usage" ? (
              tokonHappyWanUsage ? (
                <>
                  <label className="field">
                    <span className="field-label">输入视频实际时长（毫秒）</span>
                    <input className="input num" type="number" inputMode="numeric" min={0} max={45_000} step={1}
                      required value={enteredInputMilliseconds} onChange={(event) => setInputMilliseconds(event.target.value)} />
                  </label>
                  <label className="field">
                    <span className="field-label">输出视频实际时长（毫秒）</span>
                    <input className="input num" type="number" inputMode="numeric" min={2_000} max={45_000} step={1}
                      required autoFocus value={usage} onChange={(event) => setUsage(event.target.value)} />
                  </label>
                </>
              ) : <label className="field">
                  <span className="field-label">{reconciliationValueLabel(outcome, usesOutputSeconds)}</span>
                  <input
                    className="input num"
                    type="number"
                    inputMode="numeric"
                    min={usesOutputSeconds ? 4 : 1}
                    max={usesOutputSeconds ? 30 : undefined}
                    step={1}
                    required
                    autoFocus
                    value={usage}
                    placeholder={reconciliationValuePlaceholder(outcome, usesOutputSeconds)}
                    onChange={(event) => setUsage(event.target.value)}
                  />
                </label>
            ) : outcome === "audio_result" ? (
              <>
                <label className="field">
                  <span className="field-label">供应商确认的原始时长（毫秒）{lockedDuration ? " · 已核实，无法修改" : ""}</span>
                  <input className="input num" type="number" inputMode="numeric" min={1} max={360000}
                    step={1} required={!lockedDuration} readOnly={lockedDuration} value={usage}
                    onChange={lockedDuration ? undefined : (event) => setUsage(event.target.value)} />
                </label>
                <label className="field">
                  <span className="field-label">{reconciliationValueLabel(outcome)}{canReuseAudioUrl ? "（原地址有效时可留空）" : "（必填）"}</span>
                  <input className="input" type="url" required={!canReuseAudioUrl}
                    value={value} placeholder={reconciliationValuePlaceholder(outcome)}
                    onChange={(event) => setValue(event.target.value)} />
                </label>
              </>
            ) : outcome ? (
              <label className="field">
                <span className="field-label">{reconciliationValueLabel(outcome)}</span>
                <input
                  className="input"
                  required
                  autoFocus
                  value={value}
                  placeholder={reconciliationValuePlaceholder(outcome)}
                  readOnly={Boolean(lockedTask)}
                  onChange={lockedTask ? undefined : (event) => setValue(event.target.value)}
                />
              </label>
            ) : null}

            <label className="field">
              <span className="field-label">
                核对依据（至少 5 字，进入审计记录，请勿填写密钥）
              </span>
              <textarea
                className="reconcile-reason"
                required
                minLength={5}
                maxLength={1000}
                value={reason}
                placeholder="如：已在供应商控制台查到任务并确认受理"
                onChange={(event) => setReason(event.target.value)}
              />
            </label>

            <div className="form-row">
              <button className="btn" type="submit" disabled={busy || !stageSupported || !outcome}>
                {busy ? "提交中…" : "提交核对结果"}
              </button>
              <button
                className="btn btn-ghost"
                type="button"
                disabled={busy}
                onClick={onClose}
              >
                取消
              </button>
            </div>
          </form>
        </div>
      </aside>
    </>
  );
}

/** 待核对镜头数随刷新变化时回报给上层，供分区标签显示待办数量。 */
export function MediaReconciliation({
  onPendingCount,
}: {
  onPendingCount?: (count: number) => void;
} = {}) {
  const [projects, setProjects] = useState<PendingProject[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");
  const [selected, setSelected] = useState<PendingRow | null>(null);

  const refresh = useCallback(async () => {
    setLoading(true);
    try {
      setProjects(await api<PendingProject[]>("/media/projects"));
      setError("");
    } catch (loadError) {
      setError(errorMessage(loadError));
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => {
    void refresh();
  }, [refresh]);

  const rows = pendingRowsOf(projects);

  useEffect(() => {
    if (loading) return;
    onPendingCount?.(rows.length);
  }, [loading, rows.length, onPendingCount]);

  return (
    <>
      <section className="pane d2">
        <div className="pane-h">
          <h2>供应商提交核对</h2>
          <div className="form-row">
            <span className="readout">{rows.length} 项待核对</span>
            <button
              className="btn btn-ghost btn-sm"
              type="button"
              disabled={loading}
              onClick={() => void refresh()}
            >
              刷新
            </button>
          </div>
        </div>

        <div className="pane-b" style={{ paddingTop: 0 }}>
          <Notice>
            此列表显示待核对的镜头、全片独白和 Seed Audio 请求。独立音频与批量成片的音频请求均在这里核对。
          </Notice>
        </div>

        <div className="pane-b flush">
          {error ? (
            <div className="pane-b">
              <Notice tone="stop" k="核对列表加载失败">
                {error}
              </Notice>
            </div>
          ) : loading ? (
            <div className="pane-b">
              <p className="readout">正在加载待核对任务…</p>
            </div>
          ) : rows.length === 0 ? (
            <div className="pane-b">
              <div className="empty" style={{ margin: "8px auto" }}>
                <h2>暂无待核对任务</h2>
                <p>
                  待确认受理结果或实际用量的任务会出现在这里。
                  <br />
                  正常制作与已结算镜头不会进入本列表。
                </p>
              </div>
            </div>
          ) : (
            <div className="table-scroll">
              <table className="table">
                <thead>
                  <tr>
                    <th scope="col">制作单</th>
                    <th scope="col">项目</th>
                    <th scope="col">阶段</th>
                    <th scope="col">待结算</th>
                    <th scope="col">已扣</th>
                    <th scope="col">更新时间</th>
                    <th scope="col" aria-label="操作" />
                  </tr>
                </thead>
                <tbody>
                  {rows.map((row) => (
                    <tr key={`${row.project.id}:${row.index}`}>
                      <td>
                        <b>{projectTitle(row.project)}</b>
                        <div className="readout">{row.project.id}</div>
                      </td>
                      <td className="num">
                        {row.index < 0 ? "全片独白" : row.shot.stage === "audio" ? "音频" : `镜头 ${row.index + 1}`} · v{row.project.version}
                      </td>
                      <td>{stageLabel(row.shot)}</td>
                      <td className="num">{row.shot.usagePending || row.shot.error === "provider_usage_missing" ? "待用量确认" : credits(pendingMediaChargeMicro(row.shot))}</td>
                      <td className="num">{credits(row.shot.chargedMicro ?? 0)}</td>
                      <td className="readout">
                        {formatShanghaiTime(row.project.updatedAt).slice(5, 16)}
                      </td>
                      <td style={{ textAlign: "right" }}>
                        <button
                          className="btn btn-ghost btn-sm"
                          type="button"
                          onClick={() =>
                            setSelected({
                              project: row.project,
                              index: row.index,
                              shot: row.shot,
                            })
                          }
                        >
                          核对
                        </button>
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
        </div>
      </section>

      {selected ? (
        <ReconcileDrawer
          key={`${selected.project.id}:${selected.index}:${selected.shot.stage ?? "unknown"}`}
          row={selected}
          onClose={() => setSelected(null)}
          onDone={() => {
            setSelected(null);
            void refresh();
          }}
        />
      ) : null}
    </>
  );
}
