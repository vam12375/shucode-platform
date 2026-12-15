import { formatMicroCredits, MICRO_CREDITS_PER_CREDIT, parseCreditsToMicro } from "@shucode-platform/contracts/credits";
import { useCallback, useEffect, useState } from "react";
import { apiWithResponse, type ApiError } from "../api.js";
import { toastOk } from "../components/Feedback.js";
import { Select } from "../components/Select.js";
import { Chip, Notice } from "../components/StatusChip.js";

interface AudioConfig {
  id: string;
  name: string;
  upstreamModel: string;
  providerId: string;
  priceVersion: string;
  priceMicroPerSecond: number;
  costMicroPerSecond: number;
}

interface Provider {
  id: string;
  name: string;
  enabled: boolean;
  baseUrl: string;
}

const path = "/media/batch-audio";
const fields = [
  ["id", "内部 ID"],
  ["name", "公开名称"],
  ["upstreamModel", "上游模型版本"],
  ["priceVersion", "价格版本"],
  ["price", "售价（credit / 分钟）"],
  ["cost", "成本（credit / 分钟）"],
] as const;

function draft(value?: AudioConfig) {
  return {
    id: value?.id ?? "batch-seed-audio",
    name: value?.name ?? "Seed Audio 1.5",
    providerId: value?.providerId ?? "",
    upstreamModel: value?.upstreamModel ?? "doubao-seed-audio-1-5-261128",
    priceVersion: value?.priceVersion ?? "",
    price: value ? formatMicroCredits(value.priceMicroPerSecond * 60) : "",
    cost: value ? formatMicroCredits(value.costMicroPerSecond * 60) : "",
  };
}

// 供应商公布分钟价，网关和存量配置使用秒价。只在表单边界换算，避免将分钟价直接乘以秒数。
function perSecond(value: string) {
  if (!/^\d+(?:\.\d{1,8})?$/.test(value) || Number(value) > 6000) return NaN;
  const minute = parseCreditsToMicro(value);
  const second = Math.round(minute / 60);
  return minute > 0 && !second ? NaN : second;
}

function effectiveRate(second: number) {
  return Number.isFinite(second) ? Number(formatMicroCredits(second * 60)) : "—";
}

function readVersion(response: Response) {
  return response.headers.get("X-Media-Catalog-Version") ?? response.headers.get("ETag");
}

export function BatchAudio({ providers }: { providers: Provider[] }) {
  const [saved, setSaved] = useState<AudioConfig>();
  const [form, setForm] = useState(draft);
  const [version, setVersion] = useState<string | null>(null);
  const [busy, setBusy] = useState(true);
  const [error, setError] = useState("");
  const [confirmDisable, setConfirmDisable] = useState(false);
  const load = useCallback(async (signal?: AbortSignal) => {
    setBusy(true);
    setError("");
    setConfirmDisable(false);
    try {
      const result = await apiWithResponse<AudioConfig | undefined>(path, { signal });
      if (signal?.aborted) return;
      const next = readVersion(result.response);
      if (!next) throw new Error("未取得 Seed Audio 配置版本，请重新读取。");
      setVersion(next);
      setSaved(result.data);
      setForm(draft(result.data));
    } catch (reason) {
      if (signal?.aborted) return;
      setVersion(null);
      setError(reason instanceof Error ? reason.message : "读取配置失败");
    } finally {
      if (!signal?.aborted) setBusy(false);
    }
  }, []);
  useEffect(() => {
    const controller = new AbortController();
    void load(controller.signal);
    return () => controller.abort();
  }, [load]);

  const candidates = providers.filter((item) => item.enabled && /\/api\/v3\/*$/.test(item.baseUrl));
  const price = perSecond(form.price);
  const cost = perSecond(form.cost);
  const validPrice = price > 0 && price * 360 <= 1000 * MICRO_CREDITS_PER_CREDIT;
  const save = async (disable = false) => {
    if (!version || busy) return;
    let config: AudioConfig | null = null;
    if (!disable) {
      if (!candidates.some((item) => item.id === form.providerId)) {
        setError("请选择已启用的 Ark 供应商。");
        return;
      }
      if (!validPrice || !(cost >= 0 && cost <= 100 * MICRO_CREDITS_PER_CREDIT)) {
        setError("单价最多保留 8 位小数，售价须大于 0，360 秒报价不能超过 1000 credit。每分钟成本需在 0 到 6000 credit 之间，非零单价换算为每秒后不能为零。");
        return;
      }
      config = {
        id: form.id.trim(), name: form.name.trim(), providerId: form.providerId,
        upstreamModel: form.upstreamModel.trim(), priceVersion: form.priceVersion.trim(),
        priceMicroPerSecond: price, costMicroPerSecond: cost,
      };
    }
    setBusy(true);
    setError("");
    try {
      const result = await apiWithResponse<AudioConfig | undefined>(path, {
        method: "PUT", headers: { "If-Match": version }, body: JSON.stringify(config),
      });
      setVersion(readVersion(result.response));
      setSaved(result.data);
      setForm(draft(result.data));
      setConfirmDisable(false);
      toastOk(disable ? "已停用 Seed Audio。独立音频与批量成片均无法用此模型新建音频任务。" : "已保存 Seed Audio 配置，两个入口的新任务均使用本次定价。");
    } catch (reason) {
      const code = (reason as ApiError).code;
      if (code === 409) setVersion(null);
      setError(code === 409 ? "Seed Audio 配置已变更。草稿已保留，请复制需要的内容后重新读取。"
        : code === 422 ? "请核对上游型号、供应商地址、价格与内部 ID。ID 不能与图片或视频型号重复。"
        : reason instanceof Error ? reason.message : "保存失败");
    } finally {
      setBusy(false);
    }
  };
  const locked = busy || !version || confirmDisable;
  return (
    <section className="pane" aria-label="Seed Audio 配置">
      <div className="pane-h">
        <h2>Seed Audio 1.5</h2>
        <Chip tone={saved ? "ok" : "mute"}>{busy ? "处理中" : saved ? "已配置" : "未配置"}</Chip>
      </div>
      <div className="pane-b">
        <p className="readout">独立音频与批量成片共用 Seed Audio 的供应商、模型和定价。独立音频通过 <code>GET /api/v1/media/audio/catalog</code> 查询可用模型。</p>
        <p className="readout">此处按分钟填写售价和成本。已有定价按原秒价折算显示，保存前请核对。每次生成一条 WAV，按供应商返回的原始时长计费。限定模型的团队还需在消费策略的模型白名单中勾选 Seed Audio。</p>
        {!candidates.length ? <Notice k="缺少可用渠道" action={{ href: "#/providers", label: "配置供应商" }}>
          请先启用支持文生音频的 Ark 供应商，API 前缀需以 /api/v3 结尾。
        </Notice> : null}
        {error ? <Notice tone="stop" k="Seed Audio 配置">{error}</Notice> : null}
        <form className="form-stack" onSubmit={(event) => { event.preventDefault(); if (!locked) void save(); }}>
          <div className="field">
            <span className="field-label">Ark 供应商</span>
            <Select ariaLabel="Ark 供应商" value={form.providerId} disabled={locked}
              options={[{ value: "", label: "选择供应商…" }, ...candidates.map((item) => ({ value: item.id, label: item.name }))]}
              onChange={(providerId) => setForm({ ...form, providerId })} />
          </div>
          <div className="form-row" style={{ flexWrap: "wrap" }}>
            {fields.map(([key, label]) => (
              <label className="field" key={key} style={{ flex: "1 1 300px" }}>
                <span className="field-label">{label}</span>
                <input className="input" name={key} required maxLength={100} disabled={locked} value={form[key]}
                  inputMode={key === "price" || key === "cost" ? "decimal" : "text"}
                  onChange={(event) => setForm({ ...form, [key]: event.target.value })} />
              </label>
            ))}
          </div>
          <p className="readout">实际售价 {effectiveRate(price)} credit / 分钟，成本 {effectiveRate(cost)} credit / 分钟。每秒单价保留 8 位小数。</p>
          <p className="readout">单条 6 分钟（360 秒）授权上限为 {validPrice ? Number(formatMicroCredits(price * 360)) : "—"} credit，实际时长由模型决定。</p>
          {confirmDisable ? <Notice tone="stop">停用会清除 Seed Audio 配置。独立音频与批量成片均无法用此模型新建音频任务。已受理的任务继续按原价结算。</Notice> : null}
          <div className="form-row">
            {confirmDisable ? <>
              <button className="btn" type="button" name="confirm-disable" disabled={busy || !version} onClick={() => void save(true)}>确认停用</button>
              <button className="btn btn-ghost" type="button" disabled={busy} onClick={() => setConfirmDisable(false)}>取消</button>
            </> : <>
              <button className="btn" type="submit" disabled={locked || !candidates.length}>保存 Seed Audio 配置</button>
              {saved ? <button className="btn btn-ghost" type="button" name="disable" disabled={locked} onClick={() => { setError(""); setConfirmDisable(true); }}>停用 Seed Audio</button> : null}
            </>}
            <button className="btn btn-ghost" type="button" disabled={busy} onClick={() => void load()}>重新读取</button>
          </div>
        </form>
      </div>
    </section>
  );
}
