import type { SelectOption } from "./components/Select.js";

export type ReconciliationOutcome =
  | "video_task"
  | "video_usage"
  | "image_task"
  | "image_result"
  | "audio_result"
  | "narration_result"
  | "narration_not_accepted"
  | "not_accepted";

const NARRATION_OUTCOMES: ReconciliationOutcome[] = ["narration_result", "narration_not_accepted"];

const IMAGE_OUTCOMES: ReconciliationOutcome[] = ["image_result", "not_accepted"];
const ASYNC_IMAGE_OUTCOMES: ReconciliationOutcome[] = ["image_task", ...IMAGE_OUTCOMES];
const VIDEO_OUTCOMES: ReconciliationOutcome[] = [
  "video_task",
  "video_usage",
  "not_accepted",
];

const OUTCOME_OPTIONS: Record<"image" | "video" | "narration" | "audio", SelectOption[]> = {
  audio: [
    { value: "audio_result", label: "音频已生成，补录原始时长与结果" },
    { value: "not_accepted", label: "确认未受理，零扣关闭" },
  ],
  narration: [
    { value: "narration_result", label: "独白已生成，补录音频结果 URL" },
    { value: "narration_not_accepted", label: "确认配音未受理，允许显式重试" },
  ],
  image: [
    { value: "image_result", label: "图片已生成，补录结果 URL" },
    { value: "not_accepted", label: "确认未受理，零扣关闭" },
  ],
  video: [
    { value: "video_task", label: "视频已受理，补录 task ID" },
    { value: "video_usage", label: "视频已完成，补录实际用量" },
    { value: "not_accepted", label: "确认未受理，零扣关闭" },
  ],
};
// 已交付镜头仅待核实用量，替换任务号或关闭请求身份会损坏原计费关联。
const VIDEO_USAGE_OPTIONS = OUTCOME_OPTIONS.video.filter(({ value }) => value === "video_usage");
const ASYNC_IMAGE_OPTIONS: SelectOption[] = [
  { value: "image_task", label: "图片已受理，补录 task ID" },
  ...OUTCOME_OPTIONS.image,
];
const ASYNC_IMAGE_MODELS = new Set([
  "gemini-nano-banana-3",
  "gpt-image-2",
  "gpt-image-2.5-flare",
  "gpt-image-2.5-sunburst",
]);

interface ReconciliationGeneration {
  entry?: string;
  kind: string;
  modelId: string;
  resolution?: string;
  duration?: number;
}

export interface MediaReconciliationProject {
  brief?: { imageModel?: string; videoModel?: string };
  canvas?: ReconciliationGeneration;
  agentGeneration?: ReconciliationGeneration;
  models?: readonly {
    id: string;
    kind: string;
    adapter?: string;
    upstreamModel: string;
    tokonSeedream?: boolean;
  }[];
}

function frozenVideoModel(project: MediaReconciliationProject) {
  // 只能依据制作单冻结的 SKU 判断，避免当前目录变更后把旧账单按错模型核对。
  const request = project.canvas ?? project.agentGeneration;
  const modelID = request
    ? request.kind === "video" ? request.modelId : undefined
    : project.brief?.videoModel;
  return modelID ? project.models?.find((item) => item.id === modelID && item.kind === "video") : undefined;
}

export function outputSecondsReconciliationProvider(
  project: MediaReconciliationProject,
): "ToAPIs" | "Tokon" | undefined {
  const model = frozenVideoModel(project);
  if (!model) return;
  if (model.adapter === "toapis" && model.upstreamModel === "magi-2") return "ToAPIs";
  if (model.adapter === "ark" && model.upstreamModel === "seedance-2.5-flash") return "Tokon";
}

export function usesTokonHappyWanVideoUsage(project: MediaReconciliationProject): boolean {
  return frozenVideoModel(project)?.adapter === "tokon-happywan";
}

function frozenImageModel(project: MediaReconciliationProject) {
  // 恢复能力必须来自本次已冻结的 SKU，不能随当前模型目录变化或误用另一个图片型号。
  const request = project.canvas ?? project.agentGeneration;
  const modelID = request
    ? request.kind === "image" ? request.modelId : undefined
    : project.brief?.imageModel;
  return modelID ? project.models?.find((item) => item.id === modelID && item.kind === "image") : undefined;
}

export function hasAsyncImageReconciliation(project: MediaReconciliationProject): boolean {
  const model = frozenImageModel(project);
  return model?.adapter === "toapis" && ASYNC_IMAGE_MODELS.has(model.upstreamModel);
}

export function requiresImageTaskResult(project: MediaReconciliationProject): boolean {
  const model = frozenImageModel(project);
  return model?.adapter === "toapis" && model.upstreamModel === "gemini-nano-banana-3";
}

export function requiresImageUsageEvidence(project: MediaReconciliationProject): boolean {
  return Boolean(frozenImageModel(project)?.tokonSeedream);
}

export function reconciliationOutcomesForStage(
  stage?: string,
  asyncImage = false,
): ReconciliationOutcome[] {
  if (stage === "image") return asyncImage ? ASYNC_IMAGE_OUTCOMES : IMAGE_OUTCOMES;
  if (stage === "video_usage") return ["video_usage"];
  if (stage === "video") return VIDEO_OUTCOMES;
  if (stage === "audio") return ["audio_result", "not_accepted"];
  if (stage === "narration") return NARRATION_OUTCOMES;
  return [];
}

export function reconciliationOptionsForStage(stage?: string, asyncImage = false): SelectOption[] {
  if (stage === "video_usage") return VIDEO_USAGE_OPTIONS;
  if (stage === "image" && asyncImage) return ASYNC_IMAGE_OPTIONS;
  if (stage === "image" || stage === "video" || stage === "narration" || stage === "audio") return OUTCOME_OPTIONS[stage];
  return [];
}

export function defaultReconciliationOutcome(
  stage?: string,
  asyncImage = false,
): ReconciliationOutcome | "" {
  if (stage === "image") return asyncImage ? "image_task" : "image_result";
  if (stage === "video_usage") return "video_usage";
  if (stage === "video") return "video_task";
  if (stage === "audio") return "audio_result";
  if (stage === "narration") return "narration_result";
  return "";
}

export function reconciliationValueLabel(
  outcome: ReconciliationOutcome | "",
  usesOutputSeconds = false,
): string {
  if (outcome === "video_task") return "视频 Task ID";
  if (outcome === "video_usage") return usesOutputSeconds ? "供应商确认的实际输出秒数" : "供应商确认的实际 token 数";
  if (outcome === "image_task") return "图片 Task ID";
  if (outcome === "image_result") return "图片结果 URL";
  if (outcome === "audio_result") return "WAV 原件地址";
  if (outcome === "narration_result") return "全片独白音频 URL";
  return "";
}

export function reconciliationValuePlaceholder(
  outcome: ReconciliationOutcome | "",
  usesOutputSeconds = false,
): string {
  if (outcome === "video_task") return "供应商返回的视频任务 ID";
  if (outcome === "video_usage") return usesOutputSeconds ? "例如 5（4–30 秒）" : "例如 108900";
  if (outcome === "image_task") return "供应商返回的图片任务 ID";
  if (outcome === "image_result") return "可直接下载的图片结果地址";
  if (outcome === "audio_result" || outcome === "narration_result") return "经供应商核实可直接下载的音频结果地址";
  return "";
}

export function isReconciliationOutcomeForStage(
  stage: string | undefined,
  outcome: ReconciliationOutcome | "",
  asyncImage = false,
): outcome is ReconciliationOutcome {
  return reconciliationOutcomesForStage(stage, asyncImage).includes(
    outcome as ReconciliationOutcome,
  );
}

// 历史项目把阶段售价写在 shot.reservedMicro；账本升级归零不应抹掉恢复价格。
export function pendingMediaChargeMicro(shot: {
  pendingChargeMicro?: number;
  reservedMicro?: number;
}): number {
  return (shot.pendingChargeMicro ?? 0) > 0
    ? shot.pendingChargeMicro!
    : shot.reservedMicro ?? 0;
}
