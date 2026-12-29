import {
  CREDIT_DECIMALS,
  MICRO_CREDITS_PER_CREDIT,
  parseCreditsToMicro,
} from "@shucode-platform/contracts/credits";

// 价格上限以 credit 为口径，再按精度换算为 micro，与服务端 media/price_limits.go 保持一致。
const MAX_UNIT_PRICE_MICRO = 100 * MICRO_CREDITS_PER_CREDIT;
const MAX_TOKEN_RATE_MICRO = 1000 * MICRO_CREDITS_PER_CREDIT;

import { memo, useCallback, useEffect, useMemo, useState } from "react";
import { Clapperboard, FileJson, Plus } from "lucide-react";
import { api, apiWithResponse, type ApiError } from "../api.js";
import { toastErr, toastOk } from "../components/Feedback.js";
import { Glyph, PageTitle } from "../components/Icon.js";
import { Select } from "../components/Select.js";
import { Chip, Notice } from "../components/StatusChip.js";
import {
  isTokonHappyWan,
  TOKON_HAPPYWAN_GROUPS,
  TOKON_HAPPYWAN_MAX_DURATION,
  TOKON_HAPPYWAN_PRESETS,
  TOKON_HAPPYWAN_RESOLUTIONS,
  tokonHappyWanPreset,
} from "../tokon-happywan.js";
import { BatchAudio } from "./BatchAudio.js";
import { MediaReconciliation } from "./MediaReconciliation.js";
import { ReferencePricing } from "./ReferencePricing.js";
import { SourceParserStatus } from "./SourceParserStatus.js";

const KIND_OPTIONS = [
  { value: "video", label: "视频" },
  { value: "image", label: "图片" },
];
const ADAPTER_OPTIONS = [
  { value: "ark", label: "Ark" },
  { value: "toapis", label: "ToAPIs" },
  { value: "tokeneasy", label: "TokenEasy" },
  { value: "tokon-happywan", label: "Tokon HappyWan" },
];
const BILLING_UNIT_OPTIONS = [
  { value: "second", label: "按秒" },
  { value: "request", label: "按次" },
  { value: "token", label: "按 Token" },
];
const RESOLUTIONS = ["480p", "720p", "1080p", "4k"];
const DEFAULT_MIN_DURATION = 4;
const DEFAULT_MAX_DURATION = 15;
const SEEDANCE_25_MAX_DURATION = 30;
const LEGACY_ARK_SEEDANCE_25_MODEL = "doubao-seedance-2-5-pro-260128";
const TOKENEASY_SEEDANCE_25_FLASH_MODEL = "doubao-seedance-2-5-flash";
const TOKON_SEEDANCE_25_FLASH_MODEL = "seedance-2.5-flash";
const TOKON_SEEDANCE_25_FLASH_PROVIDER = "Tokon Seedance9折Neptune Flash";
const TOKON_BASE_URLS = ["https://tokon.tech", "https://tokon.tech/v1", "https://tokon.tech/api/v3"];
const TOKON_HAPPYWAN_PROVIDERS = TOKON_HAPPYWAN_GROUPS.map((group) => group.providerName);
const TOKON_SEEDREAM_50_PROVIDER = "Tokon 7折Seedream";
const TOKON_SEEDREAM_55_PROVIDER = "Tokon 8.5折Seedream 5.5";
const TOKON_SEEDREAM_RESOLUTIONS = ["1K", "1.5K", "2K"];
const TOKON_SEEDREAM_IMAGE_MODELS = new Map([
  ["doubao-seedream-5-0-flash-260915", { provider: TOKON_SEEDREAM_50_PROVIDER, freeInputs: 0, maxPixels: [8_300_000], freeReferences: true }],
  ["doubao-seedream-5-0-pro-260628", { provider: TOKON_SEEDREAM_50_PROVIDER, freeInputs: 1, maxPixels: [2_610_000, 8_300_000], freeReferences: false }],
  ["doubao-seedream-5-5-261028", { provider: TOKON_SEEDREAM_55_PROVIDER, freeInputs: 0, maxPixels: [2_610_000, 4_630_000, 8_300_000], freeReferences: false }],
]);

function isTokonSeedreamProvider(provider: ProviderOption, name: string): boolean {
  return provider.name === name && TOKON_BASE_URLS.includes(provider.baseUrl.replace(/\/+$/, ""));
}

function isTokonHappyWanProvider(provider: ProviderOption, name: string): boolean {
  return provider.name === name && TOKON_BASE_URLS.includes(provider.baseUrl.replace(/\/+$/, ""));
}

function isTokonHappyWanAdapter(draft: Pick<MediaModelDraft, "adapter" | "upstreamModel">): boolean {
  return draft.adapter === "tokon-happywan" && isTokonHappyWan(draft.upstreamModel);
}

function hasIndependentReferencePrice(draft: Pick<MediaModelDraft, "adapter" | "upstreamModel">): boolean {
  return isTokonHappyWanAdapter(draft) || draft.adapter === "toapis" && draft.upstreamModel.trim() === "kling-4.0";
}

/** Seedance 2.5（Ark / ToAPIs 标准版与 Ext）已开放 4–30 秒；其余 2.0 仍为 4–15 秒。 */
function isArkSeedance25(upstreamModel: string): boolean {
  // Ark 官方型号为 doubao-seedance-2-5-260628；同家族带日期的型号共享时长能力。
  return /^doubao-seedance-2-5-(?:[a-z0-9]+-)*\d{6}$/.test(upstreamModel.trim());
}

function isArkSeedance25Flash(upstreamModel: string): boolean {
  return /^doubao-seedance-2-5-flash-\d{6}$/.test(upstreamModel.trim());
}

function isTokonSeedance25Flash(upstreamModel: string): boolean {
  return upstreamModel.trim() === TOKON_SEEDANCE_25_FLASH_MODEL;
}

function isTokonSeedanceFlashProvider(provider: ProviderOption): boolean {
  return provider.name === TOKON_SEEDANCE_25_FLASH_PROVIDER && TOKON_BASE_URLS.includes(provider.baseUrl.replace(/\/+$/, ""));
}

function isTokonSeedanceProvider(provider: ProviderOption): boolean {
  return TOKON_BASE_URLS.includes(provider.baseUrl.replace(/\/+$/, "")) &&
    ![TOKON_SEEDREAM_50_PROVIDER, TOKON_SEEDREAM_55_PROVIDER, ...TOKON_HAPPYWAN_PROVIDERS].includes(provider.name);
}

function seedanceModelMaxDuration(upstreamModel: string): number {
  const upstream = upstreamModel.trim();
  const tokon26 = tokonSeedance26Preset(upstream);
  if (tokon26) return tokon26.maxDuration;
  return upstream === "seedance-2-5" || upstream === "seedance-2.5-ext" || upstream === TOKENEASY_SEEDANCE_25_FLASH_MODEL || isArkSeedance25(upstream) || isTokonSeedance25Flash(upstream)
    ? SEEDANCE_25_MAX_DURATION
    : DEFAULT_MAX_DURATION;
}

// 同一模型的同类任务共用一张卡。分辨率档位是卡内价格行，保存时仍按每档一条模型下发，
// 因此服务端目录与结算口径保持不变。按 Token 计费的档位各自保存普通和含视频费率。
const SEEDANCE_PRESETS = [
  {
    key: "seedance-mini",
    name: "Seedance 2.0 mini",
    upstreamModel: "doubao-seedance-2-0-mini-260615",
    tiers: [
      { id: "seedance-2.0-mini-480p", resolution: "480p" },
      { id: "seedance-2.0-mini-720p", resolution: "720p" },
    ],
  },
  {
    key: "seedance-fast",
    name: "Seedance 2.0 fast",
    upstreamModel: "doubao-seedance-2-0-fast-260128",
    tiers: [
      { id: "seedance-2.0-fast-480p", resolution: "480p" },
      { id: "seedance-2.0-fast-720p", resolution: "720p" },
    ],
  },
  {
    key: "seedance-base",
    name: "Seedance 2.0",
    upstreamModel: "doubao-seedance-2-0-260128",
    tiers: [
      { id: "seedance-2.0-480p", resolution: "480p" },
      { id: "seedance-2.0-720p", resolution: "720p" },
      { id: "seedance-2.0-1080p", resolution: "1080p" },
      { id: "seedance-2.0-4k", resolution: "4k" },
    ],
  },
] as const;

// Ark Doubao-Seedance 2.5：单段 30 秒，单次最多 50 个参考素材（30 图 + 10 视频 + 10 音频）。
// 预设只补价格档位，不填真实成本与售价。
const ARK_SEEDANCE_25_PRESETS = [
  {
    key: "seedance-25",
    name: "Seedance 2.5",
    upstreamModel: "doubao-seedance-2-5-260628",
    billingUnit: "token",
    minDuration: 4,
    maxDuration: SEEDANCE_25_MAX_DURATION,
    tiers: [
      { id: "seedance-2.5-480p", resolution: "480p" },
      { id: "seedance-2.5-720p", resolution: "720p" },
      { id: "seedance-2.5-1080p", resolution: "1080p" },
    ],
  },
] as const;

function tokonSeedanceTier(version: string, resolution: string, cost: number, referenceCost: number) {
  const sale = (amount: number) => priceInputValue(Math.ceil(parseCreditsToMicro(amount) * 10 / 7));
  return {
    id: `tokon-seedance-${version}-${resolution}`,
    resolution,
    tokenCostCredits: String(cost),
    tokenPriceCredits: sale(cost),
    videoReferenceTokenCostCredits: String(referenceCost),
    videoReferenceTokenPriceCredits: sale(referenceCost),
  };
}

const TOKON_SEEDANCE_PRESETS = {
  "seedance": {
    name: "Tokon Seedance 2.0",
    upstreamModel: "doubao-seedance-2-0-260128",
    billingUnit: "token",
    tiers: [
      tokonSeedanceTier("2.0", "480p", 41.4, 25.2),
      tokonSeedanceTier("2.0", "720p", 41.4, 25.2),
      tokonSeedanceTier("2.0", "1080p", 45.9, 27.9),
      tokonSeedanceTier("2.0", "4k", 23.4, 14.4),
    ],
  },
  "seedance25": {
    name: "Tokon Seedance 2.5",
    upstreamModel: "doubao-seedance-2-5-260628",
    billingUnit: "second",
    priceVersion: "v2",
    minDuration: DEFAULT_MIN_DURATION,
    maxDuration: SEEDANCE_25_MAX_DURATION,
    tiers: [
      { id: "tokon-seedance-2.5-480p", resolution: "480p", costCredits: "0.6", priceCredits: "0.9" },
      { id: "tokon-seedance-2.5-720p", resolution: "720p", costCredits: "1.36", priceCredits: "2" },
      { id: "tokon-seedance-2.5-1080p", resolution: "1080p", costCredits: "3.39", priceCredits: "5" },
    ],
  },
  "seedance25flash": {
    name: "Tokon Seedance 2.5 Flash",
    upstreamModel: TOKON_SEEDANCE_25_FLASH_MODEL,
    billingUnit: "second",
    minDuration: DEFAULT_MIN_DURATION,
    maxDuration: SEEDANCE_25_MAX_DURATION,
    tiers: [
      { id: "tokon-seedance-2.5-flash-480p", resolution: "480p", costCredits: "0.39775050", priceCredits: "0.56821500" },
      { id: "tokon-seedance-2.5-flash-720p", resolution: "720p", costCredits: "0.89424000", priceCredits: "1.27748572" },
    ],
  },
  seedance26: {
    name: "Tokon Seedance 2.6",
    upstreamModel: "doubao-seedance-2-6",
    billingUnit: "token",
    minDuration: DEFAULT_MIN_DURATION,
    maxDuration: 30,
    tiers: [
      tokonSeedanceTier("2.6", "720p", 63, 37.8),
      tokonSeedanceTier("2.6", "1080p", 69.3, 41.4),
      tokonSeedanceTier("2.6", "4k", 27.9, 17.1),
    ],
  },
  seedance26flash: {
    name: "Tokon Seedance 2.6 Flash",
    upstreamModel: "doubao-seedance-2-6-flash",
    billingUnit: "token",
    minDuration: DEFAULT_MIN_DURATION,
    maxDuration: 30,
    tiers: [
      tokonSeedanceTier("2.6-flash", "720p", 25.2, 15.3),
      tokonSeedanceTier("2.6-flash", "1080p", 22.5, 13.5),
    ],
  },
} as const;

function tokonSeedance26Preset(upstreamModel: string) {
  const { seedance26, seedance26flash } = TOKON_SEEDANCE_PRESETS;
  return [seedance26, seedance26flash].find((preset) => preset.upstreamModel === upstreamModel.trim());
}

function tokonHappyWanReference(): NonNullable<MediaModelDraft["videoReference"]> {
  return {
    enabled: true,
    inputSecondPricing: true,
    maxDurationSeconds: String(TOKON_HAPPYWAN_MAX_DURATION),
    maxImages: "50",
    maxAudioSeconds: String(TOKON_HAPPYWAN_MAX_DURATION),
    tokenCostCredits: "0",
    tokenPriceCredits: "0",
  };
}

const ARK_SEEDANCE_25_FLASH_PRESETS = [{
  name: "Seedance 2.5 Flash",
  upstreamModel: "doubao-seedance-2-5-flash-261115",
  billingUnit: "token",
  minDuration: 4,
  maxDuration: SEEDANCE_25_MAX_DURATION,
  tiers: ["480p", "720p"].map((resolution) => ({
    id: `seedance-2.5-flash-${resolution}`, resolution,
    tokenCostCredits: "46", tokenPriceCredits: "65.714286",
    videoReferenceTokenCostCredits: "28", videoReferenceTokenPriceCredits: "40",
  })),
}] as const;

const TOKENEASY_SEEDANCE_25_FLASH_PRESETS = [{
  name: "TokenEasy Seedance 2.5 Flash",
  upstreamModel: TOKENEASY_SEEDANCE_25_FLASH_MODEL,
  billingUnit: "token",
  minDuration: DEFAULT_MIN_DURATION,
  maxDuration: SEEDANCE_25_MAX_DURATION,
  tiers: ["480p", "720p"].map((resolution) => ({
    id: `tokeneasy-seedance-2.5-flash-${resolution}`, resolution,
    tokenCostCredits: "34.5", tokenPriceCredits: "34.5",
    videoReferenceTokenCostCredits: "21", videoReferenceTokenPriceCredits: "21",
  })),
}] as const;

const TOAPIS_SEEDANCE_PRESETS = SEEDANCE_PRESETS.map((preset) => ({
  ...preset,
  name: `ToAPIs ${preset.name}`,
  upstreamModel: preset.key === "seedance-base" ? "seedance-2" : `seedance-2-${preset.key.slice("seedance-".length)}`,
  tiers: preset.tiers.map((tier) => ({ ...tier, id: `toapis-${tier.id}` })),
}));

type MediaBillingUnit = "second" | "request" | "token";

// Seedance 2.5 家族已开放 4–30 秒；Ext 为按次计费，上游按输出时长分两档：
// 4–14 秒 8.75 credit/req，15–30 秒 17.5 credit/req（1 credit = ¥1）。
const TOAPIS_SEEDANCE_25_PRESETS = [
  {
    upstreamModel: "seedance-2-5",
    name: "ToAPIs Seedance 2.5",
    billingUnit: "token" as const,
    minDuration: 4,
    maxDuration: SEEDANCE_25_MAX_DURATION,
    tiers: [
      { resolution: "480p", tokenCostCredits: "70", tokenPriceCredits: "70", videoReferenceTokenCostCredits: "42", videoReferenceTokenPriceCredits: "42" },
      { resolution: "720p", tokenCostCredits: "70", tokenPriceCredits: "70", videoReferenceTokenCostCredits: "42", videoReferenceTokenPriceCredits: "42" },
      { resolution: "1080p", tokenCostCredits: "77", tokenPriceCredits: "77", videoReferenceTokenCostCredits: "46", videoReferenceTokenPriceCredits: "46" },
    ].map((tier) => ({ ...tier, id: `toapis-seedance-2-5-${tier.resolution}` })),
  },
  {
    upstreamModel: "seedance-2.5-ext",
    name: "ToAPIs Seedance 2.5 Ext",
    billingUnit: "request" as const,
    minDuration: 4,
    maxDuration: SEEDANCE_25_MAX_DURATION,
    tiers: [{
      id: "toapis-seedance-2.5-ext-720p",
      resolution: "720p",
      costCredits: "8.75",
      priceCredits: "8.75",
      videoReferenceTokenCostCredits: "0",
      videoReferenceTokenPriceCredits: "0",
      requestPriceTiers: [
        { minDuration: 4, maxDuration: 14, costCredits: "8.75", priceCredits: "8.75" },
        { minDuration: 15, maxDuration: 30, costCredits: "17.5", priceCredits: "17.5" },
      ],
    }],
  },
] as const;

const TOAPIS_KLING_PRESETS = [
  {
    upstreamModel: "kling-4.0",
    name: "ToAPIs Kling 4.0",
    tiers: [
      {
        id: "toapis-kling-4.0-720p",
        resolution: "720p",
        costCredits: "1.1",
        priceCredits: "1.1",
        videoReferenceCostCredits: "1.32",
        videoReferencePriceCredits: "1.32",
      },
      {
        id: "toapis-kling-4.0-1080p",
        resolution: "1080p",
        costCredits: "1.65",
        priceCredits: "1.65",
        videoReferenceCostCredits: "1.97",
        videoReferencePriceCredits: "1.97",
      },
    ],
  },
] as const;

const TOAPIS_WAN_PRESETS = [
  {
    upstreamModel: "wan3.0-video",
    name: "ToAPIs Wan 3.0",
    minDuration: 2,
    maxDuration: 30,
    tiers: [
      { id: "toapis-wan3.0-video-480p", resolution: "480p", costCredits: "0.2303", priceCredits: "0.35" },
      { id: "toapis-wan3.0-video-720p", resolution: "720p", costCredits: "0.4606", priceCredits: "0.7" },
      { id: "toapis-wan3.0-video-1080p", resolution: "1080p", costCredits: "0.9205", priceCredits: "1.4" },
    ],
  },
  {
    upstreamModel: "wan3.0-video-prime",
    name: "ToAPIs Wan 3.0 Prime",
    minDuration: 2,
    maxDuration: 30,
    tiers: [
      { id: "toapis-wan3.0-video-prime-480p", resolution: "480p", costCredits: "0.3598", priceCredits: "0.476" },
      { id: "toapis-wan3.0-video-prime-720p", resolution: "720p", costCredits: "0.7203", priceCredits: "0.98" },
      { id: "toapis-wan3.0-video-prime-1080p", resolution: "1080p", costCredits: "1.44", priceCredits: "1.96" },
    ],
  },
] as const;

// MAGI-2 输出固定 1080p，按成功输出秒数计费；参考素材不增加费用。
const TOAPIS_MAGI_PRESETS = [{
  upstreamModel: "magi-2",
  name: "ToAPIs MAGI-2",
  minDuration: 4,
  maxDuration: 30,
  tiers: [{
    id: "toapis-magi-2-1080p",
    resolution: "1080p",
  }],
}] as const;

function isWanModel(upstream: string): boolean {
  return TOAPIS_WAN_PRESETS.some((preset) => preset.upstreamModel === upstream.trim());
}

function isMagiModel(upstream: string): boolean {
  return upstream.trim() === "magi-2";
}

const TOAPIS_MINIMAX_CAPABILITIES: Record<string, { resolutions: readonly string[]; minDuration: number; videoReference: boolean }> = {
  "MiniMax-H3": { resolutions: ["768p", "2K"], minDuration: 4, videoReference: true },
  "MiniMax-H3-Max": { resolutions: ["480p", "768p"], minDuration: 4, videoReference: true },
  "MiniMax-H3-Max-Turbo": { resolutions: ["480p", "768p"], minDuration: 4, videoReference: false },
};
const TOAPIS_KLING_CAPABILITY = { minDuration: 3, maxDuration: 30, maxImages: 10 } as const;
const TOAPIS_MINIMAX_PRESETS = Object.entries(TOAPIS_MINIMAX_CAPABILITIES).map(([upstreamModel, capability]) => ({
  name: `ToAPIs ${upstreamModel.replace("MiniMax-", "MiniMax ")}`,
  upstreamModel,
  tiers: capability.resolutions.map((resolution) => ({ id: `toapis-${upstreamModel.toLowerCase()}-${resolution}`, resolution })),
}));

const TOAPIS_IMAGE_RESOLUTIONS = ["1K", "2K", "4K"];
const TOAPIS_GPT_IMAGE_PRESETS = [
  { upstreamModel: "gpt-image-2", name: "ToAPIs GPT Image 2" },
  { upstreamModel: "gpt-image-2.5-flare", name: "ToAPIs GPT Image 2.5 Flare" },
  { upstreamModel: "gpt-image-2.5-sunburst", name: "ToAPIs GPT Image 2.5 Sunburst" },
];

const NANO_BANANA_3 = "gemini-nano-banana-3";
const NANO_BANANA_MODES = [
  { imageTask: undefined, label: "生成与编辑", resolutions: ["1K", "2K", "4K", "8K"], detail: "支持最多 14 张参考图、透明背景与搜索。按实际出图张数结算，单次最多 30 张。" },
  { imageTask: "layer", label: "位图分层", resolutions: ["1K", "2K", "4K", "8K"], detail: "支持文字生成图层或参考图拆层。按 4 张估价，按实际图层数结算，单次最多 30 张。" },
  { imageTask: "svg_layering", label: "分层 SVG", resolutions: ["1K", "2K"], detail: "每次交付可编辑 SVG 和 PNG 预览图，合计按 2 张结算。" },
  { imageTask: "upscale", label: "批量超分", resolutions: ["2K", "4K", "8K"], detail: "每次放大 1–14 张图片，按实际交付张数结算。8K 超分要求每张原图超过 2,097,152 像素。" },
] as const;
type ImageTask = (typeof NANO_BANANA_MODES)[number]["imageTask"];

function nanoBananaMode(draft: Pick<MediaModelDraft, "adapter" | "kind" | "upstreamModel" | "imageTask">) {
  if (draft.adapter !== "toapis" || draft.kind !== "image" || draft.upstreamModel.trim() !== NANO_BANANA_3) return;
  return NANO_BANANA_MODES.find((mode) => mode.imageTask === draft.imageTask);
}

function isToapisProvider(provider: ProviderOption): boolean {
  try {
    return provider.enabled && ["toapis.com", "toapis.cn", "api.toapis.com", "api.toapis.cn"].includes(new URL(provider.baseUrl).hostname);
  } catch {
    return false;
  }
}

function minimaxCapability(upstreamModel: string) {
  return Object.hasOwn(TOAPIS_MINIMAX_CAPABILITIES, upstreamModel)
    ? TOAPIS_MINIMAX_CAPABILITIES[upstreamModel]
    : undefined;
}

const SEEDREAM_PRESETS = [
  { id: "seedream-5.0-pro", name: "Seedream 5.0 Pro", upstreamModel: "doubao-seedream-5-0-pro-260628" },
  { id: "seedream-5.0-flash", name: "Seedream 5.0 Flash", upstreamModel: "doubao-seedream-5-0-flash-260915" },
  { id: "seedream-5.0-lite", name: "Seedream 5.0 Lite", upstreamModel: "doubao-seedream-5-0-lite-260128" },
  { id: "seedream-4.5", name: "Seedream 4.5", upstreamModel: "doubao-seedream-4-5-251128" },
  { id: "seedream-4.0", name: "Seedream 4.0", upstreamModel: "doubao-seedream-4-0-250828" },
] as const;

interface MediaModelRoute {
  providerId: string;
  priority: number;
  weight: number;
  enabled: boolean;
}

export interface MediaRouteDraft {
  providerId: string;
  priority: string;
  weight: string;
  enabled: boolean;
}

interface MediaModel {
  imagePricing?: ImagePricing;
  tokonSeedream?: boolean;
  imageTask?: ImageTask;
  id: string;
  name: string;
  displayName?: string;
  kind: "image" | "video";
  // 旧目录没有此字段，缺省视为启用。
  enabled?: boolean;
  providerId: string;
  routes?: MediaModelRoute[];
  upstreamModel: string;
  adapter: string;
  resolutions: string[];
  aspectRatios?: string[];
  minDuration?: number;
  maxDuration?: number;
  // 旧目录的枚举时长；仅显式转换后才改为连续区间。
  durations?: number[];
  costMicro: number;
  billingUnit?: MediaBillingUnit | "image";
  tokenCostMicroPerMillion?: number;
  tokenPriceMicroPerMillion?: number;
  requestPriceTiers?: { minDuration: number; maxDuration: number; priceMicro: number; costMicro: number }[];
  generateAudio: boolean;
  priceMicro: number;
  priceVersion: string;
  videoReference?: {
    maxDurationSeconds: number;
    inputSecondPricing?: boolean;
    maxImages: number;
    maxSegments?: number;
    maxAudioSeconds?: number;
    costMicro: number;
    priceMicro: number;
    tokenCostMicroPerMillion: number;
    tokenPriceMicroPerMillion: number;
  };
}

interface ProviderOption {
  id: string;
  name: string;
  baseUrl: string;
  enabled: boolean;
}

export interface MediaModelDraft {
  imagePricing?: ImagePricingDraft;
  tokonSeedream?: boolean;
  imageTask?: ImageTask;
  // 本地分组标识，只用于「一卡多档」的渲染，不下发 API。
  familyId: string;
  id: string;
  name: string;
  displayName?: string;
  kind: "image" | "video";
  enabled?: boolean;
  providerId: string;
  routes?: MediaRouteDraft[];
  upstreamModel: string;
  adapter?: string;
  resolutions: string[];
  // 平台按 adapter/upstream 派生的只读能力，不回写目录配置。
  supportedAspectRatios?: string[];
  minDuration: string;
  maxDuration: string;
  legacyDurations?: number[];
  costCredits: string;
  billingUnit?: MediaBillingUnit;
  tokenCostCredits?: string;
  tokenPriceCredits?: string;
  // 按次计费的时长分档；空数组按整段固定 PriceMicro 计费。
  requestPriceTiers?: {
    minDuration: string;
    maxDuration: string;
    costCredits: string;
    priceCredits: string;
  }[];
  generateAudio: boolean;
  priceCredits: string;
  priceVersion: string;
  videoReference?: {
    enabled: boolean;
    maxDurationSeconds: string;
    inputSecondPricing?: boolean;
    maxImages: string;
    maxSegments?: string;
    // 0 = 不发送参考音频；非零为单段音频上限秒数。缺省与 0 等价。
    maxAudioSeconds?: string;
    tokenCostCredits: string;
    tokenPriceCredits: string;
    // 按秒/按次的输入视频独立价格；缺省时回退到档位主价格。
    costCredits?: string;
    priceCredits?: string;
  };
}

export interface MediaFamilyGroup {
  id: string;
  indexes: number[];
}

// Seedance 的 4–15 秒能力是连续整数区间。历史目录可能还带有 [4, 5, 10, 15]
// 之类的旧枚举；加载和保存时统一成连续区间，避免控制台继续传播过时说法。
function isSeedanceVideoModel(model: Pick<MediaModel, "kind" | "upstreamModel"> | Pick<MediaModelDraft, "kind" | "upstreamModel">): boolean {
  return model.kind === "video" && model.upstreamModel.trim().toLowerCase().includes("seedance");
}

function errorMessage(error: unknown): string {
  return error instanceof Error ? error.message : "操作失败";
}

interface ImagePricing {
  inputPriceMicro: number;
  inputCostMicro: number;
  freeInputs?: number;
  outputTiers: { maxPixels: number; priceMicro: number; costMicro: number }[];
}
interface ImagePricingDraft {
  inputPriceCredits: string;
  inputCostCredits: string;
  freeInputs?: number;
  outputTiers: { maxPixels: number; priceCredits: string; costCredits: string }[];
}
function imagePricingDraft(pricing: ImagePricing): ImagePricingDraft {
  if (!pricing || !Array.isArray(pricing.outputTiers)) throw new Error("图片像素计价必须包含输入价格和输出分档。");
  const rates = [pricing.inputPriceMicro, pricing.inputCostMicro, ...pricing.outputTiers.flatMap((tier) => [tier.priceMicro, tier.costMicro])];
  if (rates.some((rate) => !Number.isSafeInteger(rate) || rate < 0 || rate > MAX_UNIT_PRICE_MICRO)) throw new Error("图片像素计价包含非法价格。");
  if (pricing.freeInputs !== undefined && (!Number.isSafeInteger(pricing.freeInputs) || pricing.freeInputs < 0)) throw new Error("免费参考图数量必须为非负整数。");
  return {
    inputPriceCredits: priceInputValue(pricing.inputPriceMicro),
    inputCostCredits: priceInputValue(pricing.inputCostMicro),
    ...(pricing.freeInputs ? { freeInputs: pricing.freeInputs } : {}),
    outputTiers: pricing.outputTiers.map((tier) => ({ maxPixels: tier.maxPixels, priceCredits: priceInputValue(tier.priceMicro), costCredits: priceInputValue(tier.costMicro) })),
  };
}
function imagePricingApi(pricing: ImagePricingDraft): ImagePricing {
  return {
    inputPriceMicro: parseCreditsToMicro(pricing.inputPriceCredits),
    inputCostMicro: parseCreditsToMicro(pricing.inputCostCredits),
    ...(pricing.freeInputs ? { freeInputs: pricing.freeInputs } : {}),
    outputTiers: pricing.outputTiers.map((tier) => ({ maxPixels: tier.maxPixels, priceMicro: parseCreditsToMicro(tier.priceCredits), costMicro: parseCreditsToMicro(tier.costCredits) })),
  };
}
function isSeedream55(draft: Pick<MediaModelDraft, "kind" | "upstreamModel" | "adapter">): boolean {
  return draft.kind === "image" && (draft.adapter ?? "ark") === "ark" && /^doubao-seedream-5-5-\d{6}$/.test(draft.upstreamModel.trim());
}

function tokonSeedreamBudget(draft: MediaModelDraft, pricing: ImagePricing) {
  const highest = pricing.outputTiers.at(-1);
  if (!highest) throw new Error("图片像素计价缺少输出档位。");
  // 已发布客户端对 Flash / Pro 使用固定预算价，实际结算使用参考图数量及输出档位。
  const inputs = isSeedream55(draft) ? 0 : 10 - (pricing.freeInputs ?? 0);
  return {
    costMicro: highest.costMicro + inputs * pricing.inputCostMicro,
    priceMicro: highest.priceMicro + inputs * pricing.inputPriceMicro,
  };
}

function previewTokonSeedreamBudget(draft: MediaModelDraft, pricing: ImagePricingDraft) {
  return tokonSeedreamBudget(draft, {
    inputPriceMicro: previewMicro(pricing.inputPriceCredits),
    inputCostMicro: previewMicro(pricing.inputCostCredits),
    freeInputs: pricing.freeInputs,
    outputTiers: pricing.outputTiers.map((tier) => ({
      maxPixels: tier.maxPixels,
      priceMicro: previewMicro(tier.priceCredits),
      costMicro: previewMicro(tier.costCredits),
    })),
  });
}

/** micro-credit → 紧凑的 credit 输入值（最多 8 位小数，去掉尾零）。 */
function priceInputValue(micro: number): string {
  return (micro / MICRO_CREDITS_PER_CREDIT)
    .toFixed(CREDIT_DECIMALS)
    .replace(/\.?0+$/, "");
}

/** 仅用于展示的宽松解析：非法或空输入按 0，避免边输入边抛错。 */
function previewMicro(value: string | undefined): number {
  const numeric = Number.parseFloat(value ?? "");
  return Number.isFinite(numeric) && numeric > 0
    ? Math.round(numeric * MICRO_CREDITS_PER_CREDIT)
    : 0;
}

function trimNumber(value: number): string {
  return String(Number(value.toFixed(CREDIT_DECIMALS)));
}

let familySequence = 0;
function nextFamilyId(): string {
  familySequence += 1;
  return `family-${familySequence}`;
}

function familyKey(
  draft: Pick<MediaModelDraft, "kind" | "providerId" | "upstreamModel" | "adapter" | "imageTask">,
): string {
  // 同一上游型号的不同图片任务分别定价，重新加载时也要保留独立卡片。
  return [draft.kind, draft.adapter ?? "ark", draft.providerId, draft.upstreamModel.trim(), draft.imageTask ?? ""].join("\u0000");
}

function isToapisGptImage(draft: Pick<MediaModelDraft, "adapter" | "kind" | "upstreamModel">): boolean {
  return draft.adapter === "toapis" && draft.kind === "image" &&
    TOAPIS_GPT_IMAGE_PRESETS.some((preset) => preset.upstreamModel === draft.upstreamModel.trim());
}

function hasResolutionTiers(draft: MediaModelDraft): boolean {
  return draft.kind === "video" || isToapisGptImage(draft) || Boolean(nanoBananaMode(draft));
}

function modelResolutions(draft: MediaModelDraft): readonly string[] {
  const mode = nanoBananaMode(draft);
  if (mode) return mode.resolutions;
  if (isToapisGptImage(draft)) return TOAPIS_IMAGE_RESOLUTIONS;
  if (isTokonHappyWanAdapter(draft)) return TOKON_HAPPYWAN_RESOLUTIONS;
  if (draft.adapter === "tokeneasy") return ["480p", "720p"];
  if (isTokonSeedance25Flash(draft.upstreamModel)) return TOKON_SEEDANCE_PRESETS.seedance25flash.tiers.map((tier) => tier.resolution);
  const tokon26 = tokonSeedance26Preset(draft.upstreamModel);
  if (tokon26) return tokon26.tiers.map((tier) => tier.resolution);
  if ((draft.adapter ?? "ark") === "ark" && draft.kind === "video" && isArkSeedance25(draft.upstreamModel)) {
    return isArkSeedance25Flash(draft.upstreamModel) ? ["480p", "720p"] : ["480p", "720p", "1080p"];
  }
  if (draft.adapter === "toapis") {
    if (isWanModel(draft.upstreamModel)) return ["480p", "720p", "1080p"];
    if (isMagiModel(draft.upstreamModel)) return ["1080p"];
    const minimax = minimaxCapability(draft.upstreamModel.trim());
    if (minimax) return minimax.resolutions;
    const seedance25 = TOAPIS_SEEDANCE_25_PRESETS.find((preset) => preset.upstreamModel === draft.upstreamModel.trim());
    if (seedance25) return seedance25.tiers.map((tier) => tier.resolution);
    if (draft.upstreamModel.trim() === "kling-4.0") return ["720p", "1080p"];
  }
  return draft.adapter === "toapis" && (draft.upstreamModel.trim() === "seedance-2-mini" || draft.upstreamModel.trim() === "seedance-2-fast")
    ? ["480p", "720p"]
    : RESOLUTIONS;
}

/** 给导入/加载的条目补充分组标识；同一供应商、上游型号及任务归入同一张卡。 */
export function assignFamilyIds(drafts: MediaModelDraft[]): MediaModelDraft[] {
  const assigned = new Map<string, string>();
  return drafts.map((draft) => {
    if (draft.familyId) return draft;
    const key = familyKey(draft);
    const existing = assigned.get(key);
    if (existing) return { ...draft, familyId: existing };
    const id = nextFamilyId();
    assigned.set(key, id);
    return { ...draft, familyId: id };
  });
}

export function groupFamilies(drafts: MediaModelDraft[]): MediaFamilyGroup[] {
  const groups = new Map<string, number[]>();
  drafts.forEach((draft, index) => {
    const list = groups.get(draft.familyId);
    if (list) list.push(index);
    else groups.set(draft.familyId, [index]);
  });
  return [...groups.entries()].map(([id, indexes]) => ({ id, indexes }));
}

function tierLabel(draft: MediaModelDraft): string {
  return hasResolutionTiers(draft) ? (draft.resolutions[0] ?? "") : "";
}

/** 卡片展示名 = 去掉档位后缀的条目名（不含兜底，供输入框直接编辑）。 */
function stripTierSuffix(draft: MediaModelDraft): string {
  const label = tierLabel(draft);
  const name = draft.name.trim();
  if (label && name.toLowerCase().endsWith(` ${label.toLowerCase()}`)) {
    return name.slice(0, name.length - label.length - 1).trim();
  }
  return name;
}

export function familyNameOf(draft: MediaModelDraft): string {
  return stripTierSuffix(draft) || draft.upstreamModel.trim() || "未命名模型";
}

function tierName(familyName: string, draft: MediaModelDraft): string {
  const label = tierLabel(draft);
  return label ? `${familyName} ${label}`.trim() : familyName;
}

function durationBounds(model: MediaModel): { min: number; max: number } {
  if (model.minDuration && model.maxDuration && model.maxDuration >= model.minDuration) {
    return { min: model.minDuration, max: model.maxDuration };
  }
  if (model.durations?.length) {
    return {
      min: Math.min(...model.durations),
      max: Math.max(...model.durations),
    };
  }
  return { min: DEFAULT_MIN_DURATION, max: DEFAULT_MAX_DURATION };
}

export function toDraft(model: MediaModel): MediaModelDraft {
  const bounds = durationBounds(model);
  const seedanceContinuous = isSeedanceVideoModel(model);
  const seedanceMax = seedanceContinuous
    ? seedanceModelMaxDuration(model.upstreamModel)
    : bounds.max;
  const hasRange = Boolean(
    model.minDuration && model.maxDuration && model.maxDuration >= model.minDuration,
  );
  return {
    familyId: "",
    ...(model.imagePricing ? { imagePricing: imagePricingDraft(model.imagePricing) } : {}),
    ...(model.tokonSeedream ? { tokonSeedream: true } : {}),
    ...(model.imageTask ? { imageTask: model.imageTask } : {}),
    id: model.id,
    name: model.name,
    // 对外名称由模型展示页管理；编辑价格必须原样保留，不能被本页字段白名单丢弃。
    ...(model.displayName !== undefined ? { displayName: model.displayName } : {}),
    kind: model.kind,
    ...(model.enabled !== undefined ? { enabled: model.enabled } : {}),
    providerId: model.providerId,
    ...(model.routes !== undefined ? { routes: model.routes.map((route) => ({ ...route, priority: String(route.priority), weight: String(route.weight) })) } : {}),
    upstreamModel: model.upstreamModel,
    adapter: model.adapter ?? "ark",
    resolutions: [...(model.resolutions ?? [])],
    ...(model.aspectRatios?.length ? { supportedAspectRatios: [...model.aspectRatios] } : {}),
    minDuration: String(seedanceContinuous ? DEFAULT_MIN_DURATION : bounds.min),
    maxDuration: String(seedanceMax),
    // 非 Seedance 的旧稀疏枚举保留兼容；Seedance 已统一为连续区间（2.5 为 4–30 秒）。
    ...(model.kind === "video" && !seedanceContinuous && !hasRange && model.durations?.length
      ? { legacyDurations: [...model.durations] }
      : {}),
    costCredits: priceInputValue(model.costMicro ?? 0),
    billingUnit: model.billingUnit === "image" ? "second" : model.billingUnit ?? "second",
    tokenCostCredits: priceInputValue(model.tokenCostMicroPerMillion ?? 0),
    tokenPriceCredits: priceInputValue(model.tokenPriceMicroPerMillion ?? 0),
    ...(model.requestPriceTiers?.length
      ? {
          requestPriceTiers: model.requestPriceTiers.map((tier) => ({
            minDuration: String(tier.minDuration),
            maxDuration: String(tier.maxDuration),
            costCredits: priceInputValue(tier.costMicro ?? 0),
            priceCredits: priceInputValue(tier.priceMicro),
          })),
        }
      : {}),
    generateAudio: model.generateAudio === true,
    priceCredits: priceInputValue(model.priceMicro),
    priceVersion: model.priceVersion,
    ...(model.videoReference
      ? {
          videoReference: {
            enabled: true,
            maxDurationSeconds: String(model.videoReference.maxDurationSeconds),
            ...(model.videoReference.inputSecondPricing ? { inputSecondPricing: true } : {}),
            maxImages: String(model.videoReference.maxImages),
            ...(model.videoReference.maxSegments ? { maxSegments: String(model.videoReference.maxSegments) } : {}),
            // 只在后台已声明时回填，避免给没有音频能力的型号凭空补字段。
            ...(model.videoReference.maxAudioSeconds
              ? { maxAudioSeconds: String(model.videoReference.maxAudioSeconds) }
              : {}),
            tokenCostCredits: priceInputValue(model.videoReference.tokenCostMicroPerMillion ?? 0),
            tokenPriceCredits: priceInputValue(model.videoReference.tokenPriceMicroPerMillion ?? 0),
            ...(hasIndependentReferencePrice(model)
              ? {
                  costCredits: priceInputValue(model.videoReference.costMicro ?? model.costMicro ?? 0),
                  priceCredits: priceInputValue(model.videoReference.priceMicro ?? model.priceMicro ?? 0),
                }
              : {}),
          },
        }
      : {}),
  };
}

export function toApiModel(draft: MediaModelDraft): MediaModel {
  const upstreamModel = draft.upstreamModel.trim();
  const imagePricing = draft.imagePricing ? imagePricingApi(draft.imagePricing) : undefined;
  const { costMicro, priceMicro } = draft.tokonSeedream && imagePricing ? tokonSeedreamBudget(draft, imagePricing) : {
    costMicro: parseCreditsToMicro(draft.costCredits || "0"),
    priceMicro: draft.priceCredits.trim() ? parseCreditsToMicro(draft.priceCredits) : 0,
  };
  const isVideo = draft.kind === "video";
  const seedanceContinuous = isSeedanceVideoModel({ ...draft, upstreamModel });
  return {
    ...(imagePricing ? { imagePricing } : {}),
    ...(draft.tokonSeedream ? { tokonSeedream: true } : {}),
    // 平台模型 ID 默认等于上游模型；手动填写后才作为独立别名保存。
    id: draft.id.trim() || upstreamModel,
    name: draft.name.trim(),
    ...(draft.displayName !== undefined ? { displayName: draft.displayName } : {}),
    kind: draft.kind,
    ...(draft.enabled !== undefined ? { enabled: draft.enabled } : {}),
    providerId: draft.providerId,
    ...(draft.routes?.length ? { routes: draft.routes.map((route) => {
      const priority = mediaRouteInteger(route.priority, 0, 1_000_000);
      const weight = mediaRouteInteger(route.weight, 1, 10_000);
      if (priority === null || weight === null) throw new Error("路由优先级或权重不是有效整数，请先修正路由池。");
      return { ...route, priority, weight };
    }) } : {}),
    upstreamModel,
    adapter: draft.adapter ?? "ark",
    ...(draft.imageTask ? { imageTask: draft.imageTask } : {}),
    // ToAPIs 图片按分辨率独立锁价，丢弃档位会回退到默认清晰度。
    resolutions: hasResolutionTiers(draft) || draft.tokonSeedream ? draft.resolutions : [],
    ...(isVideo
      ? seedanceContinuous
        ? { minDuration: Number(draft.minDuration), maxDuration: Number(draft.maxDuration) }
        : draft.legacyDurations !== undefined
        ? { durations: [...draft.legacyDurations] }
        : {
            minDuration: Number(draft.minDuration),
            maxDuration: Number(draft.maxDuration),
          }
      : {}),
    costMicro,
    ...(draft.billingUnit !== "second" ? { billingUnit: draft.billingUnit } : {}),
    ...(draft.billingUnit === "request" && draft.requestPriceTiers?.length
      ? {
          requestPriceTiers: draft.requestPriceTiers.map((tier) => ({
            minDuration: Number(tier.minDuration),
            maxDuration: Number(tier.maxDuration),
            costMicro: parseCreditsToMicro(tier.costCredits || "0"),
            priceMicro: parseCreditsToMicro(tier.priceCredits || "0"),
          })),
        }
      : {}),
    ...(draft.billingUnit === "token" || parseCreditsToMicro(draft.tokenCostCredits || "0") > 0 || parseCreditsToMicro(draft.tokenPriceCredits || "0") > 0
      ? {
          tokenCostMicroPerMillion: parseCreditsToMicro(draft.tokenCostCredits || "0"),
          tokenPriceMicroPerMillion: parseCreditsToMicro(draft.tokenPriceCredits || "0"),
        }
      : {}),
    generateAudio: isVideo ? draft.generateAudio : false,
    priceMicro,
    priceVersion: draft.priceVersion.trim(),
    ...(isVideo && draft.videoReference?.enabled
      ? {
          videoReference: {
            maxDurationSeconds: Number(draft.videoReference.maxDurationSeconds),
            ...(draft.videoReference.inputSecondPricing ? { inputSecondPricing: true } : {}),
            maxImages: Number(draft.videoReference.maxImages),
            ...(Number(draft.videoReference.maxSegments || "1") > 1 ? { maxSegments: Number(draft.videoReference.maxSegments) } : {}),
            ...(Number(draft.videoReference.maxAudioSeconds || "0") > 0
              ? { maxAudioSeconds: Number(draft.videoReference.maxAudioSeconds) }
              : {}),
            // 旧目录沿用档位主价格，独立输入秒价从各档参考配置读取。
            costMicro: hasIndependentReferencePrice(draft)
              ? parseCreditsToMicro(draft.videoReference.costCredits ?? draft.costCredits ?? "0")
              : costMicro,
            priceMicro: hasIndependentReferencePrice(draft)
              ? parseCreditsToMicro(draft.videoReference.priceCredits ?? draft.priceCredits ?? "0")
              : priceMicro,
            tokenCostMicroPerMillion: parseCreditsToMicro(
              draft.videoReference.tokenCostCredits || "0",
            ),
            tokenPriceMicroPerMillion: parseCreditsToMicro(
              draft.videoReference.tokenPriceCredits || "0",
            ),
          },
        }
      : {}),
  };
}

// 共享字段只有卡片一个编辑入口；逐档副本仅用于兼容现有目录 API 和保留导入冲突证据。
function sharedConfiguration(draft: MediaModelDraft): Partial<MediaModelDraft> {
  const videoReference = draft.videoReference ? { ...draft.videoReference } : undefined;
  return {
    displayName: draft.displayName,
    imageTask: draft.imageTask,
    kind: draft.kind,
    enabled: draft.enabled,
    providerId: draft.providerId,
    upstreamModel: draft.upstreamModel,
    adapter: draft.adapter ?? "ark",
    ...(draft.billingUnit !== undefined ? { billingUnit: draft.billingUnit } : {}),
    ...(draft.billingUnit !== "token" && draft.tokenCostCredits !== undefined ? { tokenCostCredits: draft.tokenCostCredits } : {}),
    ...(draft.billingUnit !== "token" && draft.tokenPriceCredits !== undefined ? { tokenPriceCredits: draft.tokenPriceCredits } : {}),
    priceVersion: draft.priceVersion,
    generateAudio: draft.generateAudio,
    minDuration: draft.minDuration,
    maxDuration: draft.maxDuration,
    legacyDurations: draft.legacyDurations ? [...draft.legacyDurations] : undefined,
    videoReference,
  };
}

function sharedFields(draft: MediaModelDraft): Record<string, unknown> {
  const vr = draft.videoReference?.enabled ? draft.videoReference : null;
  return {
    类型: draft.kind,
    启用状态: draft.enabled !== false,
    上游供应商: draft.providerId,
    上游模型: draft.upstreamModel.trim(),
    适配器: draft.adapter ?? "ark",
    图片任务: draft.imageTask,
    价格版本: draft.priceVersion.trim(),
    原生音频: draft.kind === "video" ? draft.generateAudio : false,
    时长能力: draft.kind === "video"
      ? [draft.minDuration.trim(), draft.maxDuration.trim(), draft.legacyDurations ?? null]
      : null,
    视频参考开关: vr !== null,
    视频参考时长上限: vr?.maxDurationSeconds.trim() ?? null,
    视频参考图上限: vr?.maxImages.trim() ?? null,
    参考音频时长上限: vr ? (vr.maxAudioSeconds ?? "0").trim() : null,
  };
}

function isTokonSeedance25Tier(draft: MediaModelDraft): boolean {
  const preset = TOKON_SEEDANCE_PRESETS.seedance25;
  return draft.adapter === "ark" && (isTokonSeedance25Flash(draft.upstreamModel) ||
    draft.upstreamModel === preset.upstreamModel && preset.tiers.some((tier) => tier.id === draft.id));
}

function usesTokonReferenceSecondPrice(draft: MediaModelDraft): boolean {
  const reference = draft.videoReference;
  return isTokonHappyWanAdapter(draft) || isTokonSeedance25Tier(draft) && draft.billingUnit === "second" &&
    Number(reference?.tokenPriceCredits ?? 0) === 0 && Number(reference?.tokenCostCredits ?? 0) === 0;
}

function deepEqualValues(a: unknown, b: unknown, skipKey?: string): boolean {
  if (Object.is(a, b)) return true;
  if (a === null || b === null || typeof a !== "object" || typeof b !== "object") return false;
  if (Array.isArray(a) !== Array.isArray(b)) return false;
  if (Array.isArray(a) && Array.isArray(b)) {
    if (a.length !== b.length) return false;
    for (let i = 0; i < a.length; i += 1) {
      if (!deepEqualValues(a[i], b[i], skipKey)) return false;
    }
    return true;
  }
  const objA = a as Record<string, unknown>;
  const objB = b as Record<string, unknown>;
  const keysA = Object.keys(objA);
  const keysB = Object.keys(objB);
  let countA = 0;
  for (const k of keysA) {
    if (k === skipKey || objA[k] === undefined) continue;
    countA += 1;
    if (!deepEqualValues(objA[k], objB[k], skipKey)) return false;
  }
  let countB = 0;
  for (const k of keysB) {
    if (k === skipKey || objB[k] === undefined) continue;
    countB += 1;
  }
  return countA === countB;
}

function sharedConflicts(drafts: MediaModelDraft[]): string[] {
  const lead = drafts[0];
  if (!lead) return [];
  const fields = sharedFields(lead);
  const others = drafts.slice(1).map(sharedFields);
  const conflicts = Object.keys(fields).filter((field) =>
    others.some((other) => !deepEqualValues(other[field], fields[field])),
  );
  // 同一组 Tokon 2.5 可包含保留原参考 Token 价的旧档和新秒价档，两者无需共享参考单价。
  const sharedRates = drafts.flatMap((draft) => {
    return !isTokonSeedance25Tier(draft) && draft.billingUnit !== "token" && draft.videoReference?.enabled ? [draft.videoReference] : [];
  });
  for (const [key, label] of [["tokenCostCredits", "视频参考 token 成本"], ["tokenPriceCredits", "视频参考 token 售价"]] as const) {
    if (new Set(sharedRates.map((reference) => reference[key].trim())).size > 1) conflicts.push(label);
  }
  return conflicts;
}

export interface DraftProblem {
  message: string;
  // 出错条目所在的卡片，供折叠清单展开定位。
  familyId: string;
}

export function findDraftProblem(
  drafts: MediaModelDraft[],
  providers: ProviderOption[],
): DraftProblem | null {
  const seen = new Set<string>();
  const imageTiers = new Set<string>();
  for (const [index, draft] of drafts.entries()) {
    const message = tierProblem(draft, index, seen, providers);
    if (message) return { message, familyId: draft.familyId };
    const mode = nanoBananaMode(draft);
    if (mode) {
      const key = familyKey(draft) + "\u0000" + draft.resolutions[0];
      if (imageTiers.has(key)) {
        return { message: `同一供应商的 Nano Banana 3「${mode.label}」${draft.resolutions[0]} 档位重复。`, familyId: draft.familyId };
      }
      imageTiers.add(key);
    }
  }
  // 旧配置或 JSON 导入会保留逐档差异；指出真实冲突，避免把合法时长误报为无法保存。
  for (const family of groupFamilies(drafts)) {
    const tiers = family.indexes.map((index) => drafts[index]);
    const conflicts = sharedConflicts(tiers);
    if (conflicts.length) {
      return {
        message: `「${familyNameOf(tiers[0])}」共享配置不一致：${conflicts.join("、")}。请在卡片中统一后再保存。`,
        familyId: family.id,
      };
    }
  }
  return null;
}

function mediaRouteInteger(value: string, min: number, max: number): number | null {
  if (!/^\d+$/.test(value.trim())) return null;
  const parsed = Number(value);
  return Number.isSafeInteger(parsed) && parsed >= min && parsed <= max ? parsed : null;
}

export function mediaRouteProblem(routes: MediaRouteDraft[] | undefined, providers: ProviderOption[]): string | null {
  if (!routes?.length) return null;
  if (routes.length > 32) return "每个档位最多配置 32 条路由。";
  const seen = new Set<string>();
  for (const route of routes) {
    if (!providers.some((provider) => provider.id === route.providerId)) return "路由池存在未选择或已删除的供应商。";
    if (seen.has(route.providerId)) return "路由池不能重复绑定同一供应商。";
    seen.add(route.providerId);
    if (mediaRouteInteger(route.priority, 0, 1_000_000) === null) return "路由优先级必须是 0–1000000 的整数。";
    if (mediaRouteInteger(route.weight, 1, 10_000) === null) return "路由权重必须是 1–10000 的整数。";
    if (typeof route.enabled !== "boolean") return "路由状态必须是布尔值。";
  }
  return null;
}

function importedRequestPriceTiers(
  value: unknown,
  index: number,
): MediaModelDraft["requestPriceTiers"] {
  if (value === undefined) return undefined;
  if (!Array.isArray(value)) throw new Error(`第 ${index + 1} 项的按次时长分档必须是数组。`);
  return value.map((raw, row) => {
    if (!raw || typeof raw !== "object" || Array.isArray(raw)) {
      throw new Error(`第 ${index + 1} 项的第 ${row + 1} 个按次分档不是对象。`);
    }
    const tier = raw as Record<string, unknown>;
    const priceMicro = Number(tier.priceMicro ?? 0);
    const costMicro = Number(tier.costMicro ?? 0);
    return {
      minDuration: String(tier.minDuration ?? ""),
      maxDuration: String(tier.maxDuration ?? ""),
      costCredits: Number.isFinite(costMicro) && costMicro >= 0 ? priceInputValue(costMicro) : "0",
      priceCredits: Number.isFinite(priceMicro) && priceMicro > 0 ? priceInputValue(priceMicro) : "",
    };
  });
}

function importedMediaRoutes(value: unknown, index: number): MediaRouteDraft[] | undefined {
  if (value === undefined) return undefined;
  if (!Array.isArray(value)) throw new Error(`第 ${index + 1} 项的路由池必须是数组。`);
  return value.map((raw) => {
    if (!raw || typeof raw !== "object" || Array.isArray(raw)) throw new Error(`第 ${index + 1} 项的路由必须是对象。`);
    const route = raw as Record<string, unknown>;
    if (typeof route.providerId !== "string" || typeof route.priority !== "number" || !Number.isSafeInteger(route.priority) || typeof route.weight !== "number" || !Number.isSafeInteger(route.weight) || typeof route.enabled !== "boolean" || Object.keys(route).some((key) => !["providerId", "priority", "weight", "enabled"].includes(key))) {
      throw new Error(`第 ${index + 1} 项的路由需提供供应商、整数优先级、整数权重和布尔启用状态；上游模型与适配器由档位共享。`);
    }
    return { providerId: route.providerId, priority: String(route.priority), weight: String(route.weight), enabled: route.enabled };
  });
}

export function validateDrafts(
  drafts: MediaModelDraft[],
  providers: ProviderOption[],
): string | null {
  return findDraftProblem(drafts, providers)?.message ?? null;
}

function tierProblem(
  draft: MediaModelDraft,
  index: number,
  seen: Set<string>,
  providers: ProviderOption[],
): string | null {
  const upstreamModel = draft.upstreamModel.trim();
  const modelID = draft.id.trim() || upstreamModel;
  const label = familyNameOf(draft) || modelID || `第 ${index + 1} 个模型`;
  if (!modelID) return `「${label}」缺少模型 ID，请先填写上游模型。`;
  if (seen.has(modelID)) return `模型 ID「${modelID}」重复，请改为唯一值。`;
  seen.add(modelID);
  if (!draft.name.trim()) return `「${label}」缺少展示名称。`;
  if (!draft.providerId) return `「${label}」未选择上游供应商。`;
  const provider = providers.find((provider) => provider.id === draft.providerId);
  if (!provider) {
    return `「${label}」引用的上游供应商已不存在，请重新选择。`;
  }
  const routeProblem = mediaRouteProblem(draft.routes, providers);
  if (routeProblem) return `「${label}」${routeProblem}`;
  if (!upstreamModel) return `「${label}」缺少上游模型 ID。`;
  const adapter = draft.adapter ?? "ark";
  if ((draft.imageTask !== undefined || upstreamModel === NANO_BANANA_3) && !nanoBananaMode(draft)) {
    return `「${label}」图片任务需要使用 ToAPIs 的 Nano Banana 3 图片模型及支持的模式。`;
  }
  const tokonSeedream = TOKON_SEEDREAM_IMAGE_MODELS.get(upstreamModel);
  const happyWan = adapter === "tokon-happywan" ? tokonHappyWanPreset(modelID) : undefined;
  if (adapter === "tokon-happywan") {
    if (!happyWan || upstreamModel !== happyWan.upstreamModel || draft.kind !== "video" || !isTokonHappyWanProvider(provider, happyWan.providerName)) {
      return `「${label}」需要使用与档位 ID 对应的 HappyWan 型号及对应折扣分组的 Tokon 渠道。`;
    }
    if (draft.routes?.length) return `「${label}」使用专用上游渠道，请从目录 JSON 移除 routes 配置。`;
    if (draft.billingUnit !== "second") return `「${label}」Tokon HappyWan 按输出秒计费。`;
    if (draft.resolutions.length !== 1 || !happyWan.tiers.some((tier) => tier.id === modelID && tier.resolution === draft.resolutions[0])) {
      return `「${label}」Tokon HappyWan 的分辨率须与档位 ID 对应（480p、720p 或 1080p）。`;
    }
    if (draft.videoReference?.enabled) {
      const ref = draft.videoReference;
      if (!ref.inputSecondPricing) return `「${label}」Tokon HappyWan 需要开启输入秒计费。`;
      if (Number(ref.tokenPriceCredits || 0) !== 0 || Number(ref.tokenCostCredits || 0) !== 0) {
        return `「${label}」Tokon HappyWan 的参考视频按秒计费。`;
      }
      const inputCost = ref.costCredits ?? draft.costCredits;
      const inputPrice = ref.priceCredits ?? draft.priceCredits;
      if (![inputCost, inputPrice].every((rate) => /^\d+(\.\d{1,8})?$/.test(rate.trim()) && Number(rate) <= 100) || Number(inputPrice) <= 0) {
        return `「${label}」Tokon HappyWan 输入视频每秒成本和售价需在 0–100 credit 之间，且售价大于 0。`;
      }
    }
  } else if (TOKON_HAPPYWAN_PROVIDERS.some((name) => name === provider.name) ||
    isTokonHappyWan(upstreamModel) && TOKON_BASE_URLS.includes(provider.baseUrl.replace(/\/+$/, ""))) {
    return `「${label}」使用 Tokon HappyWan 渠道时，需要配置对应折扣分组适配器。`;
  }
  if (draft.tokonSeedream) {
    if (!tokonSeedream || adapter !== "ark" || draft.kind !== "image" || !isTokonSeedreamProvider(provider, tokonSeedream.provider)) {
      return `「${label}」需要使用 Ark 适配器和对应的 Tokon Seedream 分组渠道。`;
    }
    if (draft.routes?.length) return `「${label}」使用专用上游渠道，请从目录 JSON 移除 routes 配置。`;
    if (draft.billingUnit !== "second") return `「${label}」按图计费。`;
    if (draft.resolutions.some((resolution) => !TOKON_SEEDREAM_RESOLUTIONS.includes(resolution))) {
      return `「${label}」支持 1K / 1.5K / 2K 分辨率。`;
    }
  }
  if (!draft.tokonSeedream && tokonSeedream && TOKON_BASE_URLS.includes(provider.baseUrl.replace(/\/+$/, ""))) {
    return `「${label}」使用 Tokon 渠道时，需要在目录 JSON 中配置 tokonSeedream 和分组计费。`;
  }
  if (isSeedream55(draft) || draft.tokonSeedream) {
    const pricing = draft.imagePricing;
    const channel = draft.tokonSeedream ? tokonSeedream : undefined;
    const maxPixels = channel?.maxPixels ?? [2_610_000, 4_630_000];
    if (!pricing || pricing.outputTiers.length !== maxPixels.length || pricing.outputTiers.some((tier, i) => tier.maxPixels !== maxPixels[i])) {
      return `「${label}」需配置输入图片价格和各输出像素分档。`;
    }
    const rates = [pricing.inputPriceCredits, pricing.inputCostCredits, ...pricing.outputTiers.flatMap((tier) => [tier.priceCredits, tier.costCredits])];
    if (rates.some((rate) => !/^\d+(\.\d{1,8})?$/.test(rate) || Number(rate) > 100)) {
      return `「${label}」图片价格需在 0–100 credit 之间，最多 8 位小数。`;
    }
    const apiPricing = imagePricingApi(pricing);
    if ((apiPricing.freeInputs ?? 0) !== (channel?.freeInputs ?? 0)) return `「${label}」免费参考图数量与上游分组不符。`;
    if (channel?.freeReferences ? apiPricing.inputPriceMicro !== 0 || apiPricing.inputCostMicro !== 0 : apiPricing.inputPriceMicro <= 0) {
      return `「${label}」参考图售价与计费规则不符。`;
    }
    if (apiPricing.outputTiers.some((tier, i) => tier.priceMicro <= 0 || channel && i > 0 && tier.priceMicro < apiPricing.outputTiers[i - 1].priceMicro)) {
      return `「${label}」输出图售价必须大于 0，Tokon 档位需按像素上限递增或持平。`;
    }
    if (channel && Object.values(tokonSeedreamBudget(draft, apiPricing)).some((rate) => rate > MAX_UNIT_PRICE_MICRO)) {
      return `「${label}」图片预算价需在 100 credit 以内。`;
    }
  } else if (draft.imagePricing) return `「${label}」当前模型不支持图片像素计费。`;
  if (adapter !== "ark" && adapter !== "toapis" && adapter !== "tokeneasy" && adapter !== "tokon-happywan") return `「${label}」适配器不受支持。`;
  if (draft.billingUnit !== "second" && draft.billingUnit !== "request" && draft.billingUnit !== "token") {
    return `「${label}」计费单位不受支持。`;
  }
  const tokon26 = tokonSeedance26Preset(upstreamModel);
  if (tokon26) {
    if (adapter !== "ark" || draft.kind !== "video" || !isTokonSeedanceProvider(provider)) {
      return `「${label}」必须使用 Ark 适配器和 Tokon Seedance 视频渠道。`;
    }
    if (draft.routes?.length) return `「${label}」使用单一上游供应商，请从目录 JSON 移除 routes 配置。`;
    const resolutions = modelResolutions(draft);
    if (draft.resolutions.length !== 1 || !resolutions.includes(draft.resolutions[0])) {
      return `「${label}」每档仅支持一个分辨率，可选 ${resolutions.join("、")}。`;
    }
    if (Number(draft.minDuration) !== tokon26.minDuration || Number(draft.maxDuration) !== tokon26.maxDuration) {
      return `「${label}」镜头时长固定为 4–30 秒。`;
    }
    if (draft.billingUnit !== "token") return `「${label}」使用按 Token 计费。`;
  }
  if (isTokonSeedance25Flash(upstreamModel)) {
    if (adapter !== "ark" || draft.kind !== "video" || !isTokonSeedanceFlashProvider(provider)) {
      return `「${label}」必须使用 Ark 适配器及 ${TOKON_SEEDANCE_25_FLASH_PROVIDER} 专用视频渠道。`;
    }
    if (draft.routes?.length) return `「${label}」使用单一上游供应商，请从目录 JSON 移除 routes 配置。`;
    if (draft.resolutions.length !== 1 || !modelResolutions(draft).includes(draft.resolutions[0])) {
      return `「${label}」Tokon Seedance 2.5 Flash 每档仅支持 480p 或 720p。`;
    }
    if (draft.billingUnit !== "second") return `「${label}」Tokon Seedance 2.5 Flash 使用按秒计费。`;
    if (Number(draft.minDuration) < DEFAULT_MIN_DURATION || Number(draft.maxDuration) > SEEDANCE_25_MAX_DURATION ||
      draft.legacyDurations?.some((duration) => duration < DEFAULT_MIN_DURATION || duration > SEEDANCE_25_MAX_DURATION)) {
      return `「${label}」Tokon Seedance 2.5 Flash 镜头时长需在 4–30 秒内。`;
    }
    if (draft.videoReference?.enabled && (Number(draft.videoReference.tokenPriceCredits || 0) !== 0 || Number(draft.videoReference.tokenCostCredits || 0) !== 0)) {
      return `「${label}」Tokon Seedance 2.5 Flash 的参考视频与普通视频共用每输出秒价格。`;
    }
  }
  if (adapter === "ark" && draft.kind === "video" && isArkSeedance25(upstreamModel) &&
    draft.resolutions.some((resolution) => !modelResolutions(draft).includes(resolution))) {
    return `「${label}」火山 Seedance 2.5${isArkSeedance25Flash(upstreamModel) ? " Flash 仅支持 480p、720p" : " 仅支持 480p、720p、1080p"}。`;
  }
  if (adapter === "tokeneasy") {
    if (draft.kind !== "video" || upstreamModel !== TOKENEASY_SEEDANCE_25_FLASH_MODEL) {
      return `「${label}」TokenEasy 仅支持已接入的 Seedance 2.5 Flash 视频模型。`;
    }
    if (draft.resolutions.some((resolution) => !modelResolutions(draft).includes(resolution))) {
      return `「${label}」TokenEasy Seedance 2.5 Flash 仅支持 480p、720p。`;
    }
    if (draft.billingUnit !== "token") return `「${label}」TokenEasy Seedance 2.5 Flash 使用按 Token 计费。`;
    if (Number(draft.minDuration) < DEFAULT_MIN_DURATION || Number(draft.maxDuration) > SEEDANCE_25_MAX_DURATION || draft.legacyDurations?.some((duration) => duration < DEFAULT_MIN_DURATION || duration > SEEDANCE_25_MAX_DURATION)) {
      return `「${label}」TokenEasy Seedance 2.5 Flash 镜头时长需在 4–30 秒内。`;
    }
  }
  if (adapter === "toapis") {
    if (draft.kind === "image") {
      if (!isToapisGptImage(draft) && !nanoBananaMode(draft)) return `「${label}」ToAPIs 仅支持已接入的 GPT Image 2 / 2.5 和 Nano Banana 3 图片模型。`;
      const resolutions = modelResolutions(draft);
      if (draft.resolutions.length !== 1 || !resolutions.includes(draft.resolutions[0])) {
        return `「${label}」每档仅支持一个分辨率，可选 ${resolutions.join("、")}。`;
      }
      if (nanoBananaMode(draft) && (draft.billingUnit !== "second" || draft.videoReference?.enabled)) return `「${label}」图片模型按张计费，不支持视频参考。`;
      if (draft.generateAudio) return `「${label}」图片模型不支持生成音频。`;
    } else {
      const minimax = minimaxCapability(upstreamModel);
      const kling = upstreamModel === "kling-4.0";
      const wan = isWanModel(upstreamModel);
      const magi = isMagiModel(upstreamModel);
      if (!minimax && !kling && !wan && !magi && !TOAPIS_SEEDANCE_PRESETS.some((preset) => preset.upstreamModel === upstreamModel) && !TOAPIS_SEEDANCE_25_PRESETS.some((preset) => preset.upstreamModel === upstreamModel)) {
        return `「${label}」ToAPIs 仅支持已接入的 Seedance 2.0 / 2.5、Kling 4.0、Wan 3.0、MiniMax H3 和 MAGI-2 视频模型。`;
      }
      if (draft.resolutions.some((resolution) => !modelResolutions(draft).includes(resolution))) {
        return `「${label}」分辨率不受该 ToAPIs 模型支持。`;
      }
      if (wan && draft.billingUnit !== "second") return `「${label}」Wan 3.0 使用按秒计费。`;
      if (magi && draft.billingUnit !== "second") return `「${label}」MAGI-2 按成功输出秒数计费。`;
      const minDuration = wan ? 2 : kling ? TOAPIS_KLING_CAPABILITY.minDuration : minimax?.minDuration ?? 4;
      const maxDuration = wan || magi ? 30 : kling
        ? TOAPIS_KLING_CAPABILITY.maxDuration
        : minimax
          ? 15
          : seedanceModelMaxDuration(upstreamModel);
      if (Number(draft.minDuration) < minDuration || Number(draft.maxDuration) > maxDuration || draft.legacyDurations?.some((duration) => duration < minDuration || duration > maxDuration)) {
        return `「${label}」该 ToAPIs 模型镜头时长需在 ${minDuration}–${maxDuration} 秒内。`;
      }
      if ((minimax || kling) && draft.generateAudio) return `「${label}」该模型音频由模型决定，不支持生成音频开关。`;
      if (minimax && !minimax.videoReference && draft.videoReference?.enabled) return `「${label}」MiniMax H3 Max Turbo 不支持视频参考。`;
      // 输出时长上限不等于参考片段上限：Seedance 2.5 输出可到 30 秒，参考片段仍限 15 秒。
      const referenceMaxDuration = kling || magi ? 30 : 15;
      if (draft.videoReference?.enabled && Number(draft.videoReference.maxDurationSeconds) > referenceMaxDuration) {
        return `「${label}」ToAPIs 视频参考片段上限为 ${referenceMaxDuration} 秒。`;
      }
      if (draft.videoReference?.enabled && draft.billingUnit !== "token" && (
        Number(draft.videoReference.tokenCostCredits || "0") !== 0 ||
        Number(draft.videoReference.tokenPriceCredits || "0") !== 0
      )) {
        return `「${label}」ToAPIs 按秒或按次计费模型不能配置视频参考 token 费率。`;
      }
    }
  }
  if (!draft.priceVersion.trim()) return `「${label}」缺少价格版本。`;
  if (!/^\d+(\.\d{1,8})?$/.test(draft.costCredits.trim())) {
    return `「${label}」成本价格式不正确（credit，最多 8 位小数）。`;
  }
  const costMicro = parseCreditsToMicro(draft.costCredits);
  if (costMicro < 0 || costMicro > MAX_UNIT_PRICE_MICRO) {
    return `「${label}」成本价需在 0–100 credit 之间。`;
  }
  if (draft.billingUnit === "token") {
    for (const [field, rawValue] of [["Token 成本", draft.tokenCostCredits], ["Token 售价", draft.tokenPriceCredits]] as const) {
      const value = rawValue ?? "";
      if (!/^\d+(\.\d{1,8})?$/.test(value.trim())) {
        return `「${label}」${field}格式不正确（credit/1M token，最多 8 位小数）。`;
      }
      const rate = parseCreditsToMicro(value);
      if (rate < 0 || rate > MAX_TOKEN_RATE_MICRO || field === "Token 售价" && rate <= 0) {
        return `「${label}」${field}需在${field === "Token 售价" ? "大于 0 且" : ""}0–1000 credit/1M token 之间。`;
      }
    }
  } else if (Number(draft.tokenCostCredits ?? 0) !== 0 || Number(draft.tokenPriceCredits ?? 0) !== 0) {
    return `「${label}」仅按 Token 计费的档位可以配置普通 Token 费率。`;
  }
  if (!/^\d+(\.\d{1,8})?$/.test(draft.priceCredits.trim()) && !(draft.billingUnit === "token" && draft.priceCredits.trim() === "")) {
    return `「${label}」单价格式不正确（credit，最多 8 位小数）。`;
  }
  const micro = draft.priceCredits.trim() ? parseCreditsToMicro(draft.priceCredits) : 0;
  if ((micro <= 0 && draft.billingUnit !== "token") || micro > MAX_UNIT_PRICE_MICRO) {
    return `「${label}」单价需在 0–100 credit 之间。`;
  }
  if (draft.requestPriceTiers?.length && draft.billingUnit !== "request") {
    return `「${label}」只有按次计费模型可以配置时长分档。`;
  }
  if (draft.kind === "video") {
    const minAllowedDuration = happyWan?.minDuration ?? 2;
    const maxAllowedDuration = happyWan ? TOKON_HAPPYWAN_MAX_DURATION : 30;
    if (draft.resolutions.length === 0) return `「${label}」至少选择一个分辨率。`;
    if (
      draft.legacyDurations !== undefined &&
      (draft.legacyDurations.length === 0 ||
        draft.legacyDurations.some(
          (duration) => !Number.isInteger(duration) || duration < minAllowedDuration || duration > maxAllowedDuration,
        ))
    ) return `「${label}」旧枚举时长必须为 ${minAllowedDuration}–${maxAllowedDuration} 秒的整数。`;
    const min = draft.minDuration.trim();
    const max = draft.maxDuration.trim();
    if (!/^\d+$/.test(min) || !/^\d+$/.test(max)) {
      return `「${label}」镜头时长区间必须为整数秒。`;
    }
    const minDuration = Number(min);
    const maxDuration = Number(max);
    if (minDuration < minAllowedDuration || maxDuration > maxAllowedDuration || minDuration > maxDuration) {
      return `「${label}」镜头时长区间需在 ${minAllowedDuration}–${maxAllowedDuration} 秒内，且起始不大于结束。`;
    }
    if (draft.billingUnit === "request" && draft.requestPriceTiers?.length) {
      let previousMax = 0;
      for (const [row, tier] of draft.requestPriceTiers.entries()) {
        if (!/^\d+$/.test(tier.minDuration.trim()) || !/^\d+$/.test(tier.maxDuration.trim())) {
          return `「${label}」第 ${row + 1} 个按次分档的时长必须为整数秒。`;
        }
        const tierMin = Number(tier.minDuration);
        const tierMax = Number(tier.maxDuration);
        if (tierMin < 2 || tierMax > 30 || tierMin > tierMax || (previousMax > 0 && tierMin !== previousMax + 1)) {
          return `「${label}」按次分档需在 2–30 秒内、连续且不重叠。`;
        }
        if (!/^\d+(\.\d{1,8})?$/.test(tier.costCredits.trim()) || !/^\d+(\.\d{1,8})?$/.test(tier.priceCredits.trim())) {
          return `「${label}」第 ${row + 1} 个按次分档的价格格式不正确（credit，最多 8 位小数）。`;
        }
        const tierCost = parseCreditsToMicro(tier.costCredits);
        const tierPrice = parseCreditsToMicro(tier.priceCredits);
        if (tierCost < 0 || tierCost > MAX_UNIT_PRICE_MICRO || tierPrice <= 0 || tierPrice > MAX_UNIT_PRICE_MICRO) {
          return `「${label}」第 ${row + 1} 个按次分档的成本/售价需在 0–100 credit 之间，且售价大于 0。`;
        }
        previousMax = tierMax;
      }
      if (Number(draft.requestPriceTiers[0].minDuration) !== minDuration || previousMax !== maxDuration) {
        return `「${label}」按次分档必须完整覆盖镜头时长 ${minDuration}–${maxDuration} 秒。`;
      }
    }
  }
  if (draft.videoReference?.enabled) {
    if (draft.kind !== "video") return `「${label}」只有视频模型可以启用视频参考。`;
    const klingReference = draft.adapter === "toapis" && draft.upstreamModel.trim() === "kling-4.0";
    const wanReference = adapter === "toapis" && isWanModel(upstreamModel);
    const magiReference = adapter === "toapis" && isMagiModel(upstreamModel);
    const arkLongReference = adapter === "ark" && (isArkSeedance25(upstreamModel) || isTokonSeedance25Flash(upstreamModel) || tokon26);
    const tokeneasyReference = adapter === "tokeneasy";
    const tokonHappyWan = isTokonHappyWanAdapter(draft);
    const referenceMinDuration = arkLongReference || tokeneasyReference || tokonHappyWan ? 2 : 1;
    const referenceMaxDuration = tokonHappyWan ? TOKON_HAPPYWAN_MAX_DURATION : wanReference ? 15 : klingReference || magiReference || arkLongReference || tokeneasyReference ? 30 : 90;
    const referenceMaxImages = tokonHappyWan ? 50 : klingReference || wanReference || magiReference ? 10 : 8;
    if (draft.videoReference.inputSecondPricing && !tokonHappyWan) return `「${label}」当前模型不支持单独计入输入秒数。`;
    if (!/^\d+$/.test(draft.videoReference.maxDurationSeconds.trim())) {
      return `「${label}」视频参考片段上限必须为 ${referenceMinDuration}–${referenceMaxDuration} 秒的整数。`;
    }
    const maxDurationSeconds = Number(draft.videoReference.maxDurationSeconds);
    if (
      !Number.isSafeInteger(maxDurationSeconds) ||
      maxDurationSeconds < referenceMinDuration ||
      maxDurationSeconds > referenceMaxDuration
    ) {
      return `「${label}」视频参考片段上限必须为 ${referenceMinDuration}–${referenceMaxDuration} 秒的整数。`;
    }
    if (!/^\d+$/.test(draft.videoReference.maxImages.trim())) {
      return `「${label}」视频参考图上限必须为 1–${referenceMaxImages} 张的整数。`;
    }
    const maxImages = Number(draft.videoReference.maxImages);
    if (!Number.isSafeInteger(maxImages) || maxImages < 1 || maxImages > referenceMaxImages) {
      return `「${label}」视频参考图上限必须为 1–${referenceMaxImages} 张的整数。`;
    }
    const segmentsRaw = (draft.videoReference.maxSegments ?? "1").trim();
    const maxSegments = Number(segmentsRaw);
    if (!/^\d+$/.test(segmentsRaw) || !Number.isSafeInteger(maxSegments) || maxSegments < 1 || maxSegments > 30) {
      return `「${label}」视频参考执行段上限必须为 1–30 段的整数。`;
    }
    // 0 表示该型号不发送参考音频；非零时必须 ≥2 秒且不超过片段上限，与平台校验同口径。
    const audioRaw = (draft.videoReference.maxAudioSeconds ?? "0").trim();
    if (!/^\d+$/.test(audioRaw)) {
      return `「${label}」参考音频上限必须为 0 或 2–90 的整数。`;
    }
    const maxAudioSeconds = Number(audioRaw);
    if (tokeneasyReference && maxAudioSeconds !== 0) return `「${label}」TokenEasy 不支持参考音频输入。`;
    if (
      !Number.isSafeInteger(maxAudioSeconds) ||
      maxAudioSeconds === 1 ||
      maxAudioSeconds > maxDurationSeconds
    ) {
      return `「${label}」参考音频上限必须为 0 或 2–${maxDurationSeconds} 的整数。`;
    }
    const rates = [
      ["token 成本", draft.videoReference.tokenCostCredits || "0"],
      ["token 售价", draft.videoReference.tokenPriceCredits || "0"],
    ] as const;
    for (const [field, value] of rates) {
      if (!/^\d+(\.\d{1,8})?$/.test(value.trim())) {
        return `「${label}」视频参考 ${field} 格式不正确（credit，最多 8 位小数）。`;
      }
      const rate = parseCreditsToMicro(value);
      if (rate < 0 || rate > MAX_TOKEN_RATE_MICRO) {
        return `「${label}」视频参考 ${field} 超出允许范围。`;
      }
      if ((tokeneasyReference || tokon26) && field === "token 售价" && rate <= 0) {
        return `「${label}」${tokon26?.name ?? "TokenEasy"} 输入视频 Token 售价必须大于 0。`;
      }
    }
  }
  return null;
}

function exampleJson(providerId: string): string {
  return JSON.stringify(
    [
      {
        id: "seedance-2.0-mini-480p",
        name: "Seedance 2.0 mini 480p",
        kind: "video",
        providerId,
        upstreamModel: "your-upstream-video-model",
        adapter: "ark",
        resolutions: ["480p"],
        minDuration: 4,
        maxDuration: 15,
        costMicro: 232_000,
        generateAudio: true,
        priceMicro: 332_000,
        priceVersion: "v1",
      },
      {
        id: "seedance-2.0-mini-720p",
        name: "Seedance 2.0 mini 720p",
        kind: "video",
        providerId,
        upstreamModel: "your-upstream-video-model",
        adapter: "ark",
        resolutions: ["720p"],
        minDuration: 4,
        maxDuration: 15,
        costMicro: 500_000,
        generateAudio: true,
        priceMicro: 750_000,
        priceVersion: "v1",
      },
      {
        id: "product-image",
        name: "商品图片",
        kind: "image",
        providerId,
        upstreamModel: "your-upstream-image-model",
        adapter: "ark",
        resolutions: [],
        costMicro: 30_000,
        generateAudio: false,
        priceMicro: 50_000,
        priceVersion: "v1",
      },
    ],
    null,
    2,
  );
}

/** 高级 JSON 导入：宽松读取字段，具体合法性交给保存前校验与服务端。 */
export function draftsFromJson(raw: string): MediaModelDraft[] {
  const parsed: unknown = JSON.parse(raw);
  if (!Array.isArray(parsed)) throw new Error("JSON 顶层必须是模型数组。");
  return parsed.map((value, index) => {
    if (!value || typeof value !== "object" || Array.isArray(value)) {
      throw new Error(`第 ${index + 1} 项不是对象。`);
    }
    const record = value as Record<string, unknown>;
    const kind =
      record.kind === "image" || record.kind === "video" ? record.kind : null;
    if (!kind) throw new Error(`第 ${index + 1} 项的 kind 必须是 image 或 video。`);
    const mode = NANO_BANANA_MODES.find((item) => item.imageTask === record.imageTask);
    if (!mode) throw new Error(`第 ${index + 1} 项的 imageTask 不受支持。`);
    const enabled = record.enabled;
    if (enabled !== undefined && typeof enabled !== "boolean") {
      throw new Error(`第 ${index + 1} 项的 enabled 必须是布尔值。`);
    }
    const upstreamModel = typeof record.upstreamModel === "string" ? record.upstreamModel : "";
    const seedanceContinuous = isSeedanceVideoModel({ kind, upstreamModel });
    const priceMicro = Number(record.priceMicro);
    const costMicro = Number(record.costMicro);
    const legacyDurations = Array.isArray(record.durations)
      ? record.durations
          .map((item) => Number(item))
          .filter((item) => Number.isInteger(item) && item > 0)
      : [];
    const minDuration =
      seedanceContinuous
        ? DEFAULT_MIN_DURATION
        : Number.isInteger(Number(record.minDuration)) && Number(record.minDuration) > 0
        ? Number(record.minDuration)
        : legacyDurations.length
          ? Math.min(...legacyDurations)
          : DEFAULT_MIN_DURATION;
    const maxDuration =
      seedanceContinuous
        ? seedanceModelMaxDuration(upstreamModel)
        : Number.isInteger(Number(record.maxDuration)) && Number(record.maxDuration) > 0
        ? Number(record.maxDuration)
        : legacyDurations.length
          ? Math.max(...legacyDurations)
          : DEFAULT_MAX_DURATION;
    const hasRange =
      Number.isInteger(Number(record.minDuration)) && Number(record.minDuration) > 0 &&
      Number.isInteger(Number(record.maxDuration)) &&
      Number(record.maxDuration) >= Number(record.minDuration);
    const requestPriceTiers = importedRequestPriceTiers(record.requestPriceTiers, index);
    let videoReference: MediaModelDraft["videoReference"];
    if (record.videoReference !== undefined) {
      if (!record.videoReference || typeof record.videoReference !== "object" || Array.isArray(record.videoReference)) {
        throw new Error(`第 ${index + 1} 项的视频参考配置必须是对象。`);
      }
      const capability = record.videoReference as Record<string, unknown>;
      const importedModel = { adapter: typeof record.adapter === "string" ? record.adapter : undefined, upstreamModel };
      const independentReferencePricing = hasIndependentReferencePrice(importedModel);
      const referencePrice = independentReferencePricing ? Number(capability.priceMicro ?? 0) : 0;
      const referenceCost = independentReferencePricing ? Number(capability.costMicro ?? 0) : 0;
      const tokenPrice = Number(capability.tokenPriceMicroPerMillion ?? 0);
      const tokenCost = Number(capability.tokenCostMicroPerMillion ?? 0);
      if (
        typeof capability.maxDurationSeconds !== "number" ||
        typeof capability.maxImages !== "number" ||
        (capability.inputSecondPricing !== undefined && typeof capability.inputSecondPricing !== "boolean") ||
        !Number.isSafeInteger(capability.maxDurationSeconds) ||
        !Number.isSafeInteger(capability.maxImages) ||
        (capability.maxSegments !== undefined &&
          (typeof capability.maxSegments !== "number" || !Number.isSafeInteger(capability.maxSegments) || capability.maxSegments < 1 || capability.maxSegments > 30)) ||
        !Number.isSafeInteger(referencePrice) || referencePrice < 0 ||
        !Number.isSafeInteger(referenceCost) || referenceCost < 0 ||
        !Number.isSafeInteger(tokenPrice) ||
        !Number.isSafeInteger(tokenCost)
      ) {
        throw new Error(`第 ${index + 1} 项的视频参考配置字段不完整。`);
      }
      videoReference = {
        enabled: true,
        maxDurationSeconds: String(capability.maxDurationSeconds),
        maxImages: String(capability.maxImages),
        ...(capability.inputSecondPricing === true ? { inputSecondPricing: true } : {}),
        ...(typeof capability.maxSegments === "number" && capability.maxSegments > 0 ? { maxSegments: String(capability.maxSegments) } : {}),
        // 导入曾漏掉参考音轨上限，导致 JSON 往返后已启用的原片音轨被关闭。
        ...(capability.maxAudioSeconds !== undefined ? { maxAudioSeconds: String(capability.maxAudioSeconds) } : {}),
        tokenCostCredits: priceInputValue(tokenCost),
        tokenPriceCredits: priceInputValue(tokenPrice),
        ...(referenceCost > 0 || isTokonHappyWanAdapter(importedModel) && capability.costMicro !== undefined ? { costCredits: priceInputValue(referenceCost) } : {}),
        ...(referencePrice > 0 ? { priceCredits: priceInputValue(referencePrice) } : {}),
      };
    }
    return {
      familyId: "",
      ...(record.imagePricing !== undefined ? { imagePricing: imagePricingDraft(record.imagePricing as ImagePricing) } : {}),
      ...(record.tokonSeedream === true ? { tokonSeedream: true } : {}),
      ...(mode.imageTask ? { imageTask: mode.imageTask } : {}),
      id: typeof record.id === "string" ? record.id : "",
      name: typeof record.name === "string" ? record.name : "",
      ...(typeof record.displayName === "string" ? { displayName: record.displayName } : {}),
      kind,
      ...(enabled !== undefined ? { enabled } : {}),
      providerId: typeof record.providerId === "string" ? record.providerId : "",
      ...(record.routes !== undefined ? { routes: importedMediaRoutes(record.routes, index) } : {}),
      upstreamModel,
      adapter: typeof record.adapter === "string" ? record.adapter : "ark",
      resolutions: Array.isArray(record.resolutions)
        ? record.resolutions.filter(
            (item): item is string => typeof item === "string",
          )
        : [],
      minDuration: String(minDuration),
      maxDuration: String(maxDuration),
      ...(kind === "video" && !seedanceContinuous && !hasRange && legacyDurations.length ? { legacyDurations } : {}),
      costCredits:
        Number.isFinite(costMicro) && costMicro >= 0
          ? priceInputValue(costMicro)
          : "0",
      billingUnit: record.billingUnit === "request" || record.billingUnit === "token"
        ? record.billingUnit
        : "second",
      tokenCostCredits: Number.isSafeInteger(Number(record.tokenCostMicroPerMillion)) && Number(record.tokenCostMicroPerMillion) >= 0
        ? priceInputValue(Number(record.tokenCostMicroPerMillion))
        : "0",
      tokenPriceCredits: Number.isSafeInteger(Number(record.tokenPriceMicroPerMillion)) && Number(record.tokenPriceMicroPerMillion) >= 0
        ? priceInputValue(Number(record.tokenPriceMicroPerMillion))
        : "0",
      ...(requestPriceTiers?.length ? { requestPriceTiers } : {}),
      generateAudio: kind === "video" && record.generateAudio === true,
      priceCredits:
        Number.isFinite(priceMicro) && priceMicro > 0
          ? priceInputValue(priceMicro)
          : "",
      priceVersion:
        typeof record.priceVersion === "string" ? record.priceVersion : "",
      ...(videoReference ? { videoReference } : {}),
    };
  });
}

const PREVIEW_PLACEHOLDER = 10;

type MediaSection = "models" | "source" | "reconcile" | "audio";

const MEDIA_SECTIONS: { id: MediaSection; label: string }[] = [
  { id: "models", label: "模型清单" },
  { id: "source", label: "原片解析与定价" },
  { id: "reconcile", label: "提交核对" },
  { id: "audio", label: "Seed Audio" },
];

type FamilyChange = "new" | "modified" | "unchanged";

/** 卡片基线：加载/保存成功时的档位快照，用于在折叠清单上标出「新增 / 已修改」。 */
interface FamilySnapshot {
  key: string;
  tiers: MediaModelDraft[];
}

/** 卡片身份（类型 + 适配器 + 供应商 + 上游模型）：导入后 familyId 会重排，只能按内容认回。 */
function familyKeyOf(drafts: MediaModelDraft[]): string {
  const lead = drafts[0];
  return lead
    ? familyKey(lead)
    : "";
}

/** 搜索命中范围：卡片名、上游模型、平台 ID 与供应商名。 */
function matchesQuery(
  tiers: MediaModelDraft[],
  query: string,
  providerName: string,
  adapter: string,
): boolean {
  if (!query) return true;
  const haystack = [
    familyNameOf(tiers[0]),
    ...tiers.flatMap((tier) => [tier.upstreamModel, tier.id, tier.displayName ?? ""]),
    providerName,
    adapter,
  ]
    .join("\n")
    .toLowerCase();
  return query.toLowerCase().split(/\s+/).every((term) => haystack.includes(term));
}

function familySnapshots(drafts: MediaModelDraft[]): Record<string, FamilySnapshot> {
  const snapshots: Record<string, FamilySnapshot> = {};
  for (const family of groupFamilies(drafts)) {
    const tiers = family.indexes.map((index) => drafts[index]);
    snapshots[family.id] = {
      key: familyKeyOf(tiers),
      tiers,
    };
  }
  return snapshots;
}

function expandedKeysOf(drafts: MediaModelDraft[], expanded: Set<string>): Set<string> {
  return new Set(
    groupFamilies(drafts)
      .filter((family) => expanded.has(family.id))
      .map((family) => familyKeyOf(family.indexes.map((index) => drafts[index]))),
  );
}

/** 保存/重新加载后保留仍存在的卡片展开状态；新条目由调用方决定。 */
function expandMatching(
  drafts: MediaModelDraft[],
  keys: Set<string>,
): Set<string> {
  return new Set(
    groupFamilies(drafts)
      .filter((family) =>
        keys.has(familyKeyOf(family.indexes.map((index) => drafts[index]))),
      )
      .map((family) => family.id),
  );
}

function familyChange(
  tiers: MediaModelDraft[],
  familyId: string,
  baseline: Record<string, FamilySnapshot>,
): FamilyChange {
  const previous = baseline[familyId] ?? Object.values(baseline).find(
    (entry) => entry.key === familyKeyOf(tiers),
  );
  if (!previous) return "new";
  // 使用结构深比替代逐键 JSON.stringify：未改动的档位引用全等（Object.is），O(1) 零分配短路。
  return deepEqualValues(tiers, previous.tiers, "familyId") ? "unchanged" : "modified";
}

function readCatalogVersion(response: Response): string | null {
  // 代理压缩会改写 ETag。优先使用目录服务的逻辑版本，旧服务仍可使用原强 ETag。
  return response.headers.get("X-Media-Catalog-Version") ?? response.headers.get("ETag");
}

export function MediaModelsPage() {
  const [drafts, setDrafts] = useState<MediaModelDraft[]>([]);
  const [providers, setProviders] = useState<ProviderOption[]>([]);
  const [loading, setLoading] = useState(true);
  const [busy, setBusy] = useState(false);
  const [dirty, setDirty] = useState(false);
  const [catalogVersion, setCatalogVersion] = useState<string | null>(null);
  const [error, setError] = useState("");
  const [advancedOpen, setAdvancedOpen] = useState(false);
  const [jsonText, setJsonText] = useState("");
  const [jsonError, setJsonError] = useState("");
  const [providerModels, setProviderModels] = useState<Record<string, string[]>>({});
  const [fetchingProvider, setFetchingProvider] = useState("");
  // 折叠清单：一次只展开正在编辑的卡片，卡片多时不必一路滚动。
  const [expandedFamilies, setExpandedFamilies] = useState<Set<string>>(new Set());
  const [baseline, setBaseline] = useState<Record<string, FamilySnapshot>>({});
  const [section, setSection] = useState<MediaSection>("models");
  // 非首屏 Tab 按首次访问懒挂载，避免打开「媒体模型」瞬间并发拉取 4 个隐藏面板接口（含全量 /media/projects）。
  const [mountedTabs, setMountedTabs] = useState<Record<MediaSection, boolean>>({
    models: true,
    source: false,
    reconcile: false,
    audio: false,
  });
  const selectSection = useCallback((next: MediaSection) => {
    setSection(next);
    setMountedTabs((prev) => (prev[next] ? prev : { ...prev, [next]: true }));
  }, []);
  const [presetsOpen, setPresetsOpen] = useState(false);
  const [query, setQuery] = useState("");
  const [kindFilter, setKindFilter] = useState<"all" | "video" | "image">("all");
  const [attentionOnly, setAttentionOnly] = useState(false);
  // 新增/校验失败后需要滚动到视野的卡片；滚动完成后清空。
  const [focusedFamily, setFocusedFamily] = useState("");
  const [pendingReconcile, setPendingReconcile] = useState(0);

  // 展开状态由调用方传入：挂载时无既往状态，放弃修改时带上当前展开的卡片。
  const load = useCallback(async (previousExpanded: Set<string> = new Set()) => {
    setLoading(true);
    setCatalogVersion(null);
    try {
      const [catalog, providerData] = await Promise.all([
        apiWithResponse<MediaModel[]>("/media/models"),
        api<{ providers: ProviderOption[] }>("/providers"),
      ]);
      const version = readCatalogVersion(catalog.response);
      if (!version) throw new Error("未取得媒体目录版本，请重新读取。");
      const next = assignFamilyIds(catalog.data.map(toDraft));
      const families = groupFamilies(next);
      setCatalogVersion(version);
      setDrafts(next);
      setProviders(providerData.providers);
      // 只有一张卡时直接展开；多卡时保持折叠，展开过的卡片按身份认回。
      setExpandedFamilies(
        families.length === 1 ? new Set([families[0].id]) : expandMatching(next, previousExpanded),
      );
      setBaseline(familySnapshots(next));
      setDirty(false);
      setError("");
      setJsonText("");
      setJsonError("");
    } catch (loadError) {
      setError(errorMessage(loadError));
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => {
    // 只在挂载时加载；放弃修改由按钮显式调用 load，并传入当前展开状态。
    void load();
  }, [load]);

  // 新增或校验失败的卡片需要出现在视野里；等它渲染完再滚动，期间不动输入焦点。
  useEffect(() => {
    if (!focusedFamily) return;
    const reduceMotion = typeof window !== "undefined" &&
      window.matchMedia?.("(prefers-reduced-motion: reduce)").matches;
    document
      .getElementById(`media-family-${focusedFamily}`)
      ?.scrollIntoView({ block: "start", behavior: reduceMotion ? "auto" : "smooth" });
    setFocusedFamily("");
  }, [focusedFamily]);

  const updateTier = (index: number, patch: Partial<MediaModelDraft>): void => {
    setDrafts((previous) =>
      previous.map((draft, itemIndex) =>
        itemIndex === index ? { ...draft, ...patch } : draft,
      ),
    );
    setDirty(true);
    setError("");
  };

  const updateFamily = (
    indexes: number[],
    patch: Partial<MediaModelDraft>,
  ): void => {
    const target = new Set(indexes);
    setDrafts((previous) =>
      previous.map((draft, index) =>
        target.has(index)
          ? {
              ...draft,
              ...patch,
              ...(patch.adapter === undefined && patch.videoReference?.enabled && draft.videoReference?.enabled
                ? {
                    videoReference: {
                      ...patch.videoReference,
                      tokenCostCredits: draft.videoReference.tokenCostCredits,
                      tokenPriceCredits: draft.videoReference.tokenPriceCredits,
                    },
                  }
                : {}),
            }
          : draft,
      ),
    );
    setDirty(true);
    setError("");
  };

  // 卡片名写回每个档位条目：展示名仍保持「系列名 + 档位」，客户端目录不变。
  const updateFamilyName = (indexes: number[], name: string): void => {
    const target = new Set(indexes);
    setDrafts((previous) =>
      previous.map((draft, index) =>
        target.has(index) ? { ...draft, name: tierName(name, draft) } : draft,
      ),
    );
    setDirty(true);
    setError("");
  };

  const updateFamilyKind = (indexes: number[], kind: "image" | "video"): void => {
    const target = new Set(indexes);
    setDrafts((previous) => {
      if (kind === "image") {
        const lead = previous[indexes[0]];
        const keepImageTiers = lead && hasResolutionTiers({ ...lead, kind });
        if (keepImageTiers && lead.kind === "image") return previous;
        // 旧 Ark 图片保持单行空档位；ToAPIs 图片按分辨率独立配置。
        return previous
          .map((draft, index) =>
            index === indexes[0]
              ? {
                  ...draft,
                  kind,
                  name: keepImageTiers ? `${familyNameOf(draft)} 1K` : familyNameOf(draft),
                  resolutions: keepImageTiers ? ["1K"] : [],
                  generateAudio: false,
                  legacyDurations: undefined,
                  supportedAspectRatios: undefined,
                  videoReference: undefined,
                }
              : draft,
          )
          .filter((_, index) => index === indexes[0] || !target.has(index));
      }
      return previous.map((draft, index) =>
        target.has(index)
          ? {
              ...draft,
              kind,
              imageTask: undefined,
              resolutions:
                draft.resolutions.length > 0 ? draft.resolutions : ["720p"],
              supportedAspectRatios: undefined,
            }
          : draft,
      );
    });
    setDirty(true);
    setError("");
  };

  const addTier = (indexes: number[], resolution: string): void => {
    const target = new Set(indexes);
    setDrafts((previous) => {
      const leadIndex = previous.findIndex((_, index) => target.has(index));
      const lead = previous[leadIndex];
      if (!lead) return previous;
      // 默认 ID 沿用既有档位 ID 的前缀（如 seedance-2.0-mini-480p → seedance-2.0-mini-1080p）。
      const idBase = lead.id.trim().replace(/-(480p|720p|768p|1080p|1k|2k|4k|8k)$/i, "");
      const next: MediaModelDraft = {
        ...lead,
        id: idBase ? `${idBase}-${nanoBananaMode(lead) ? resolution.toLowerCase() : resolution}` : "",
        name: tierName(familyNameOf(lead), { ...lead, resolutions: [resolution] }),
        resolutions: [resolution],
        costCredits: "0",
        tokenCostCredits: "0",
        tokenPriceCredits: "",
        priceCredits: "",
        videoReference: lead.videoReference
          ? { ...lead.videoReference, enabled: true, tokenCostCredits: "0", tokenPriceCredits: "0" }
          : undefined,
      };
      const copy = [...previous];
      copy.splice(leadIndex + 1, 0, next);
      return copy;
    });
    setDirty(true);
    setError("");
  };

  const removeTier = (index: number): void => {
    setDrafts((previous) => previous.filter((_, itemIndex) => itemIndex !== index));
    setDirty(true);
    setError("");
  };

  const removeFamily = (indexes: number[]): void => {
    const target = new Set(indexes);
    setDrafts((previous) => previous.filter((_, index) => !target.has(index)));
    setDirty(true);
    setError("");
  };

  const toggleFamily = (familyId: string): void => {
    setExpandedFamilies((previous) => {
      const next = new Set(previous);
      if (next.has(familyId)) next.delete(familyId);
      else next.add(familyId);
      return next;
    });
  };

  // 新增或出错定位：清掉筛选让卡片可见，再展开并滚动过去。
  const revealFamilies = (familyIds: string[], focus: boolean): void => {
    const target = new Set(familyIds);
    if (!target.size) return;
    setQuery("");
    setKindFilter("all");
    setAttentionOnly(false);
    setExpandedFamilies((previous) => {
      const next = new Set(previous);
      for (const familyId of target) next.add(familyId);
      return next;
    });
    if (focus) setFocusedFamily(familyIds[0]);
  };

  const addModel = (): void => {
    const fallbackProvider =
      providers.find((provider) => provider.enabled)?.id ?? providers[0]?.id ?? "";
    const familyId = nextFamilyId();
    setDrafts((previous) => [
      ...previous,
      {
        familyId,
        id: "",
        name: "",
        kind: "video",
        providerId: fallbackProvider,
        upstreamModel: "",
        resolutions: ["720p"],
        minDuration: String(DEFAULT_MIN_DURATION),
        maxDuration: String(DEFAULT_MAX_DURATION),
        costCredits: "0",
        billingUnit: "second",
        tokenCostCredits: "0",
        tokenPriceCredits: "0",
        generateAudio: false,
        priceCredits: "",
        priceVersion: "v1",
      },
    ]);
    setDirty(true);
    setError("");
    revealFamilies([familyId], true);
  };

  const preferredProvider = (): string => {
    const candidates = providers.filter((provider) => !TOKON_HAPPYWAN_PROVIDERS.some((name) => name === provider.name));
    const ark = candidates.find((provider) =>
      provider.baseUrl?.includes("ark.cn-beijing.volces.com"),
    );
    return ark?.id ?? candidates.find((provider) => provider.enabled)?.id ?? candidates[0]?.id ?? "";
  };

  const addVideoPresets = (source: "ark" | "toapis" | "tokon" | "tokeneasy", family: keyof typeof TOKON_SEEDANCE_PRESETS | "minimax" | "seedance25ext" | "kling" | "wan" | "magi" = "seedance", relayProviderId?: string): void => {
    const adapter = source === "tokon" ? "ark" : source;
    const tokonFlash = source === "tokon" && family === "seedance25flash";
    const tokonPreset = source === "tokon" && family in TOKON_SEEDANCE_PRESETS
      ? TOKON_SEEDANCE_PRESETS[family as keyof typeof TOKON_SEEDANCE_PRESETS] : undefined;
    const tokon26 = tokonPreset && tokonSeedance26Preset(tokonPreset.upstreamModel);
    const familyName = tokonPreset ? tokonPreset.name : family === "wan" ? "Wan 3.0 / Prime" : family === "magi" ? "MAGI-2" : family === "minimax" ? "MiniMax H3" : family === "seedance25flash" ? "Seedance 2.5 Flash" : family === "seedance25" ? "Seedance 2.5" : family === "seedance25ext" ? "Seedance 2.5 Ext" : family === "kling" ? "Kling 4.0" : "Seedance 2.0";
    const toapisProvider = providers.find(isToapisProvider);
    const providerId = source === "tokon" || source === "tokeneasy"
      ? relayProviderId
      : adapter === "ark" ? preferredProvider() : toapisProvider?.id;
    if (!providerId) {
      toastErr(tokonFlash
        ? `请先在「上游供应商」创建「${TOKON_SEEDANCE_25_FLASH_PROVIDER}」，Base URL 填写 https://tokon.tech/v1。请使用已开通 Flash 的 Seedance9折Neptune 分组密钥。`
        : tokon26
        ? "请先在「上游供应商」启用 Tokon 视频渠道，Base URL 填写 https://tokon.tech/v1，使用已开通 Seedance 2.6 的 Seedance9折Neptune 分组密钥。"
        : source === "tokon"
        ? "请先在「上游供应商」启用 Tokon 视频渠道，Base URL 填写 https://tokon.tech/v1，并使用对应模型的分组密钥。"
        : source === "tokeneasy"
          ? "请先在「上游供应商」启用 TokenEasy，Base URL 填写 https://api.tokeneasy.com.cn/v1 与已开通模型的密钥。"
        : adapter === "ark"
          ? "请先在「上游供应商」创建并配置 Ark API 前缀"
          : "请先在「上游供应商」新增 ToAPIs，填写 https://toapis.com/v1 或 https://toapis.cn/v1 与密钥；自定义代理可通过新增模型选择 ToAPIs 适配器。", "缺少供应商");
      return;
    }
    const existing = new Set(
      drafts.map((draft) => draft.id.trim() || draft.upstreamModel.trim()),
    );
    const additions: MediaModelDraft[] = [];
    const upgrades = new Map<string, Partial<MediaModelDraft>>();
    const touched: string[] = [];
    const presets = tokonPreset ? [tokonPreset]
      : source === "tokeneasy" ? TOKENEASY_SEEDANCE_25_FLASH_PRESETS
      : family === "seedance25flash" ? ARK_SEEDANCE_25_FLASH_PRESETS : family === "wan" ? TOAPIS_WAN_PRESETS : family === "minimax"
      ? TOAPIS_MINIMAX_PRESETS
      : family === "seedance25"
        ? adapter === "ark" ? ARK_SEEDANCE_25_PRESETS : TOAPIS_SEEDANCE_25_PRESETS.filter((preset) => preset.upstreamModel === "seedance-2-5")
        : family === "seedance25ext"
          ? TOAPIS_SEEDANCE_25_PRESETS.filter((preset) => preset.upstreamModel === "seedance-2.5-ext")
          : family === "kling"
            ? TOAPIS_KLING_PRESETS
            : family === "magi"
              ? TOAPIS_MAGI_PRESETS
            : adapter === "toapis" ? TOAPIS_SEEDANCE_PRESETS : SEEDANCE_PRESETS;
    const referenceMaxDuration = tokon26 || family === "seedance25flash" || family === "magi" || (source === "tokon" && family === "seedance25") ? "30" : "15";
    for (const preset of presets) {
      const repairsArkSeedance25 = source === "ark" && family === "seedance25";
      const existingFamily = drafts.find(
        (draft) =>
          draft.kind === "video" &&
          (draft.adapter ?? "ark") === adapter &&
          draft.providerId === providerId &&
          (draft.upstreamModel.trim() === preset.upstreamModel ||
            repairsArkSeedance25 && draft.upstreamModel.trim() === LEGACY_ARK_SEEDANCE_25_MODEL),
      );
      const familyId = existingFamily?.familyId ?? nextFamilyId();
      const before = additions.length;
      const tokonSecond = source === "tokon" && (family === "seedance25" || tokonFlash);
      for (const tier of preset.tiers) {
        // 已有档位可以自定义平台 ID，补档时按同卡实际分辨率去重。
        if (tokon26 && existingFamily && drafts.some((draft) => draft.familyId === familyId && draft.resolutions.includes(tier.resolution))) continue;
        const tierPricing = tier as typeof tier & {
          costCredits?: string;
          priceCredits?: string;
          tokenCostCredits?: string;
          tokenPriceCredits?: string;
          videoReferenceTokenCostCredits?: string;
          videoReferenceTokenPriceCredits?: string;
          videoReferenceCostCredits?: string;
          videoReferencePriceCredits?: string;
          requestPriceTiers?: readonly {
            minDuration: number;
            maxDuration: number;
            costCredits: string;
            priceCredits: string;
          }[];
        };
        if (existing.has(tier.id)) {
          if (source === "tokon" || source === "tokeneasy") continue;
          // 2.5 预设同时承担存量升级：已存在的档位补到 4–30 秒；
          // 尚无分档的按次档位补上预设的两档价格（已有自定义分档不覆盖）。
          const target = drafts.find((draft) => (draft.id.trim() || draft.upstreamModel.trim()) === tier.id);
          if (target) {
            const patch: Partial<MediaModelDraft> = {};
            // 旧预设曾填写不存在的型号；显式补齐预设时修正，保留自定义型号与价格。
            if (repairsArkSeedance25 && (target.adapter ?? "ark") === "ark" &&
              target.upstreamModel.trim() === LEGACY_ARK_SEEDANCE_25_MODEL) {
              patch.upstreamModel = preset.upstreamModel;
            }
            if ("minDuration" in preset && "maxDuration" in preset) {
              patch.minDuration = String(preset.minDuration);
              patch.maxDuration = String(preset.maxDuration);
            }
            if (tierPricing.requestPriceTiers?.length && !target.requestPriceTiers?.length) {
              patch.requestPriceTiers = tierPricing.requestPriceTiers.map((band) => ({
                minDuration: String(band.minDuration),
                maxDuration: String(band.maxDuration),
                costCredits: band.costCredits,
                priceCredits: band.priceCredits,
              }));
            }
            if (Object.keys(patch).length > 0) {
              upgrades.set(tier.id, patch);
              touched.push(familyId);
            }
          }
          continue;
        }
        additions.push({
          familyId,
          id: tier.id,
          name: `${preset.name} ${tier.resolution}`,
          kind: "video",
          providerId,
          upstreamModel: preset.upstreamModel,
          adapter,
          resolutions: [tier.resolution],
          minDuration: String(family === "minimax" ? TOAPIS_MINIMAX_CAPABILITIES[preset.upstreamModel]!.minDuration : "minDuration" in preset ? preset.minDuration : DEFAULT_MIN_DURATION),
          maxDuration: String(family === "kling" || family === "magi" ? 30 : "maxDuration" in preset ? preset.maxDuration : DEFAULT_MAX_DURATION),
          costCredits: tierPricing.costCredits ?? "0",
          billingUnit: "billingUnit" in preset ? preset.billingUnit : "second",
          tokenCostCredits: tierPricing.tokenCostCredits ?? (repairsArkSeedance25 ? "" : "0"),
          tokenPriceCredits: tierPricing.tokenPriceCredits ?? (repairsArkSeedance25 ? "" : "0"),
          generateAudio: family !== "minimax" && family !== "kling",
          priceCredits: tierPricing.priceCredits ?? "",
          priceVersion: "priceVersion" in preset ? preset.priceVersion : "v1",
          ...(family === "wan" ? {
            videoReference: {
              enabled: true,
              maxDurationSeconds: "15",
              maxImages: "10",
              maxSegments: "1",
              tokenCostCredits: "0",
              tokenPriceCredits: "0",
            },
          } : {}),
          ...(tierPricing.requestPriceTiers?.length
            ? {
                requestPriceTiers: tierPricing.requestPriceTiers.map((band) => ({
                  minDuration: String(band.minDuration),
                  maxDuration: String(band.maxDuration),
                  costCredits: band.costCredits,
                  priceCredits: band.priceCredits,
                })),
              }
            : {}),
          ...("videoReferenceTokenPriceCredits" in tierPricing || tokonSecond ? {
            videoReference: {
              enabled: true,
              maxDurationSeconds: referenceMaxDuration,
              maxImages: "8",
              maxSegments: "1",
              ...(tokonFlash || tokon26 ? { maxAudioSeconds: referenceMaxDuration } : {}),
              tokenCostCredits: tierPricing.videoReferenceTokenCostCredits ?? "0",
              tokenPriceCredits: tierPricing.videoReferenceTokenPriceCredits ?? "0",
            },
          } : {}),
          ...(family === "kling" ? {
            videoReference: {
              enabled: true,
              maxDurationSeconds: "30",
              maxImages: "10",
              maxSegments: "1",
              tokenCostCredits: "0",
              tokenPriceCredits: "0",
              costCredits: tierPricing.videoReferenceCostCredits ?? "0",
              priceCredits: tierPricing.videoReferencePriceCredits ?? "0",
            },
          } : {}),
          ...(family === "magi" ? {
            videoReference: {
              enabled: true,
              maxDurationSeconds: "30",
              maxImages: "10",
              maxSegments: "1",
              maxAudioSeconds: "30",
              tokenCostCredits: "0",
              tokenPriceCredits: "0",
            },
          } : {}),
          // 补档必须继承卡片共享配置；默认值会与旧枚举、音频或价格版本冲突并阻塞保存。
          ...(existingFamily ? sharedConfiguration(existingFamily) : {}),
          // 旧卡片可能还含 Token 档位；补齐的 Tokon 2.5 档位使用本档秒价，仅继承原参考能力。
          ...(tokonSecond && existingFamily ? {
            billingUnit: "second",
            tokenCostCredits: "0",
            tokenPriceCredits: "0",
            videoReference: existingFamily.videoReference && {
              ...existingFamily.videoReference, tokenCostCredits: "0", tokenPriceCredits: "0",
            },
          } : {}),
          ...(repairsArkSeedance25 ? { upstreamModel: preset.upstreamModel } : {}),
          ...(existingFamily && (!tokon26 || existingFamily.videoReference?.enabled) && "videoReferenceTokenPriceCredits" in tierPricing ? {
            videoReference: {
              ...(existingFamily.videoReference ?? {
                enabled: true,
                maxDurationSeconds: referenceMaxDuration,
                maxImages: "8",
                maxSegments: "1",
              }),
              enabled: true,
              tokenCostCredits: tierPricing.videoReferenceTokenCostCredits ?? "0",
              tokenPriceCredits: tierPricing.videoReferenceTokenPriceCredits ?? "0",
            },
          } : {}),
        });
      }
      if (additions.length > before) touched.push(familyId);
    }
    if (additions.length === 0 && upgrades.size === 0) {
      toastErr(`${adapter === "toapis" ? "ToAPIs " : ""}${familyName} 条目都已在目录中，请直接编辑现有条目`, "无需重复添加");
      return;
    }
    setDrafts((previous) => {
      const patched = previous.map((draft) => {
        const patch = upgrades.get(draft.id.trim() || draft.upstreamModel.trim());
        return patch ? { ...draft, ...patch } : draft;
      });
      return [...patched, ...additions];
    });
    setDirty(true);
    setError("");
    revealFamilies(touched, true);
    setPresetsOpen(false);
    toastOk(
      [
        additions.length ? `已加入 ${additions.length} 个档位条目` : "",
        upgrades.size ? `已升级 ${upgrades.size} 个存量档位的时长/分档` : "",
      ].filter(Boolean).join("，") + (additions.length ? family === "wan" || tokon26 ? "，已填入成本与售价，请确认后保存" : "，请确认供应商并填写成本和售价" : ""),
      `已处理 ${adapter === "toapis" ? "ToAPIs " : ""}${familyName} 系列`,
    );
  };

  const addHappyWanModels = (preset: (typeof TOKON_HAPPYWAN_PRESETS)[number]): void => {
    const provider = providers.find((option) => isTokonHappyWanProvider(option, preset.providerName));
    if (!provider) {
      toastErr(`请先在「上游供应商」中使用「${preset.providerName}」预设。`, "缺少供应商");
      return;
    }
    const existingFamily = drafts.find((draft) => draft.providerId === provider.id &&
      draft.adapter === "tokon-happywan" && draft.upstreamModel.trim() === preset.upstreamModel);
    const familyId = existingFamily?.familyId ?? nextFamilyId();
    const additions = preset.tiers.filter((tier) => !drafts.some((draft) => draft.id.trim() === tier.id));
    if (!additions.length) {
      toastErr(`${preset.name} 的档位已在目录中。`, "无需重复添加");
      return;
    }
    setDrafts((previous) => [...previous, ...additions.map((tier): MediaModelDraft => ({
      familyId,
      id: tier.id,
      name: `${existingFamily ? familyNameOf(existingFamily) : preset.name} ${tier.resolution}`,
      kind: "video",
      providerId: provider.id,
      upstreamModel: preset.upstreamModel,
      adapter: "tokon-happywan",
      resolutions: [tier.resolution],
      minDuration: String(preset.minDuration),
      maxDuration: String(TOKON_HAPPYWAN_MAX_DURATION),
      billingUnit: "second",
      costCredits: tier.costCredits,
      priceCredits: tier.priceCredits,
      generateAudio: true,
      priceVersion: "v1",
      ...(existingFamily ? sharedConfiguration(existingFamily) : {}),
      videoReference: existingFamily && !existingFamily.videoReference?.enabled ? undefined : {
        ...(existingFamily?.videoReference ?? tokonHappyWanReference()),
        costCredits: tier.inputCostCredits,
        priceCredits: tier.inputPriceCredits,
      },
    }))]);
    setDirty(true);
    setError("");
    revealFamilies([familyId], true);
    setPresetsOpen(false);
    toastOk(`已加入 ${additions.length} 个档位，请确认价格后保存。`, preset.name);
  };

  const addSeedreamModels = (): void => {
    const providerId = preferredProvider();
    if (!providerId) {
      toastErr("请先在「上游供应商」创建并配置 Ark API 前缀", "缺少供应商");
      return;
    }
    const existing = new Set(
      drafts.map((draft) => draft.id.trim() || draft.upstreamModel.trim()),
    );
    const additions = SEEDREAM_PRESETS.filter((preset) => !existing.has(preset.id));
    if (additions.length === 0) {
      toastErr("Seedream 条目都已在目录中，请直接编辑现有条目", "无需重复添加");
      return;
    }
    const families = additions.map(() => nextFamilyId());
    setDrafts((previous) => [
      ...previous,
      ...additions.map((preset, index) => ({
        familyId: families[index],
        id: preset.id,
        name: preset.name,
        kind: "image" as const,
        providerId,
        upstreamModel: preset.upstreamModel,
        resolutions: [],
        minDuration: String(DEFAULT_MIN_DURATION),
        maxDuration: String(DEFAULT_MAX_DURATION),
        costCredits: "0",
        billingUnit: "second" as const,
        tokenCostCredits: "0",
        tokenPriceCredits: "0",
        generateAudio: false,
        priceCredits: "",
        priceVersion: "v1",
      })),
    ]);
    setDirty(true);
    setError("");
    revealFamilies(families, true);
    setPresetsOpen(false);
    toastOk(
      `已加入 ${additions.length} 个图片模型，请填写成本和售价`,
      "已加入 Seedream",
    );
  };

  const addSeedream55Model = (): void => {
    const providerId = preferredProvider();
    if (!providerId) { toastErr("请先配置 Ark 上游供应商", "缺少供应商"); return; }
    if (drafts.some(isSeedream55)) { toastErr("Seedream 5.5 已在目录中，请编辑现有条目", "无需重复添加"); return; }
    const familyId = nextFamilyId();
    setDrafts((previous) => [...previous, {
      familyId, id:"seedream-5.5", name:"Seedream 5.5", kind:"image", adapter:"ark", providerId,
      upstreamModel:"doubao-seedream-5-5-261028", resolutions:[], minDuration:"4", maxDuration:"15",
      billingUnit:"second", tokenCostCredits:"0", tokenPriceCredits:"0", generateAudio:false,
      costCredits:"0.23", priceCredits:"0.328572", priceVersion:"v1",
      imagePricing:{ inputCostCredits:"0.05", inputPriceCredits:"0.071429", outputTiers:[
        {maxPixels:2_610_000, costCredits:"0.13", priceCredits:"0.185715"},
        {maxPixels:4_630_000, costCredits:"0.23", priceCredits:"0.328572"},
      ]},
    }]);
    setDirty(true); setError(""); revealFamilies([familyId], true); setPresetsOpen(false);
    toastOk("已加入图片模型与输入/像素分档价格，请确认供应商后保存", "已加入 Seedream 5.5");
  };

  const addToapisImageModels = (series: "GPT Image" | "Nano Banana 3", providerId?: string): void => {
    if (!providerId) {
      toastErr("请先新增 ToAPIs 供应商并填写账号支持的 API 地址与密钥；自定义代理可通过新增模型选择 ToAPIs 适配器。", "缺少供应商");
      return;
    }
    const existing = new Set(drafts.map((draft) => draft.id.trim() || draft.upstreamModel.trim()));
    const additions: MediaModelDraft[] = [];
    const touched: string[] = [];
    const presets = series === "Nano Banana 3"
      ? NANO_BANANA_MODES.map((mode) => ({ ...mode, upstreamModel: NANO_BANANA_3, name: `Nano Banana 3 ${mode.label}` }))
      : TOAPIS_GPT_IMAGE_PRESETS.map((preset) => ({ ...preset, imageTask: undefined, resolutions: TOAPIS_IMAGE_RESOLUTIONS }));
    for (const preset of presets) {
      const family = drafts.filter((draft) => draft.kind === "image" && draft.adapter === "toapis" &&
        draft.providerId === providerId && draft.upstreamModel.trim() === preset.upstreamModel && draft.imageTask === preset.imageTask);
      const existingFamily = family[0];
      const familyId = existingFamily?.familyId ?? nextFamilyId();
      const name = existingFamily ? familyNameOf(existingFamily) : preset.name;
      const taskSuffix = preset.imageTask ? "-" + preset.imageTask.replace("_", "-") : "";
      const before = additions.length;
      for (const resolution of preset.resolutions) {
        const id = `toapis-${preset.upstreamModel}${taskSuffix}-${resolution.toLowerCase()}`;
        if (existing.has(id) || family.some((draft) => draft.resolutions.includes(resolution))) continue;
        additions.push({
          familyId, id, name: `${name} ${resolution}`, kind: "image",
          providerId, upstreamModel: preset.upstreamModel, adapter: "toapis", imageTask: preset.imageTask,
          resolutions: [resolution], minDuration: String(DEFAULT_MIN_DURATION),
          maxDuration: String(DEFAULT_MAX_DURATION), costCredits: "0", generateAudio: false,
          billingUnit: "second" as const, tokenCostCredits: "0", tokenPriceCredits: "0",
          priceCredits: "", priceVersion: "v1",
          ...(existingFamily ? sharedConfiguration(existingFamily) : {}),
        });
      }
      if (additions.length > before) touched.push(familyId);
    }
    if (!additions.length) {
      toastErr(`${series} 条目都已在目录中，请直接编辑现有档位`, "无需重复添加");
      return;
    }
    setDrafts((previous) => [...previous, ...additions]);
    setDirty(true);
    setError("");
    revealFamilies(touched, true);
    setPresetsOpen(false);
    toastOk(`已加入 ${additions.length} 个图片档位，请确认供应商地址并填写每张成本和售价`, `已加入 ToAPIs ${series}`);
  };

  // 平台模型 ID 默认跟随上游模型；用户手动改过 ID 后不再覆盖。
  const updateUpstreamModel = (indexes: number[], value: string): void => {
    const target = new Set(indexes);
    const tokon26 = tokonSeedance26Preset(value);
    setDrafts((previous) =>
      previous.map((draft, index) => {
        if (!target.has(index)) return draft;
        const currentID = draft.id.trim();
        const mirrorID = currentID === "" || currentID === draft.upstreamModel.trim();
        return {
          ...draft,
          upstreamModel: value,
          ...(value.trim() !== NANO_BANANA_3 ? { imageTask: undefined } : {}),
          ...(tokon26 ? { minDuration: String(tokon26.minDuration), maxDuration: String(tokon26.maxDuration), legacyDurations: undefined } : {}),
          supportedAspectRatios: undefined,
          ...(mirrorID ? { id: value } : {}),
        };
      }),
    );
    setDirty(true);
    setError("");
  };

  const fetchModels = async (providerId: string, indexes: number[]): Promise<void> => {
    if (!providerId) {
      toastErr("请先为模型选择上游供应商", "无法获取模型");
      return;
    }
    const adapter = drafts[indexes[0]]?.adapter ?? "ark";
    const kind = drafts[indexes[0]]?.kind ?? "video";
    const cacheKey = `${adapter}:${kind}:${providerId}`;
    setFetchingProvider(cacheKey);
    try {
      // ToAPIs 文档只保证 /v1/models，不能先请求可能返回站点 HTML 的根 /models。
      const data = await api<{ models: string[] }>(
        `/providers/${encodeURIComponent(providerId)}/models?${adapter === "toapis" ? `type=${kind}&adapter=toapis` : "base=prefix"}`,
      );
      setProviderModels((previous) => ({
        ...previous,
        [cacheKey]: data.models,
      }));
      const current = drafts[indexes[0]]?.upstreamModel.trim() ?? "";
      if (data.models.length === 1 && !current) {
        updateUpstreamModel(indexes, data.models[0]);
        toastOk(`已自动填入唯一模型「${data.models[0]}」`, "已获取");
      } else if (data.models.length === 0) {
        toastErr("供应商返回的模型列表为空，请手动填写上游模型 ID", "未获取到模型");
      } else {
        toastOk(`获取到 ${data.models.length} 个模型，请在列表中选择`, "已获取");
      }
    } catch (fetchError) {
      toastErr(errorMessage(fetchError), "获取模型失败");
    } finally {
      setFetchingProvider("");
    }
  };

  const save = async (): Promise<void> => {
    if (!catalogVersion || loading || busy) return;
    const problem = findDraftProblem(drafts, providers);
    if (problem) {
      setError(problem.message);
      // 折叠清单里看不到出错的卡片：展开并滚动过去，省去逐个翻找。
      revealFamilies([problem.familyId], true);
      toastErr(problem.message, "无法保存");
      return;
    }
    setBusy(true);
    setError("");
    const previousExpanded = expandedKeysOf(drafts, expandedFamilies);
    try {
      const saved = await apiWithResponse<MediaModel[]>("/media/models", {
        method: "PUT",
        headers: { "If-Match": catalogVersion },
        body: JSON.stringify(drafts.map(toApiModel)),
      });
      setCatalogVersion(readCatalogVersion(saved.response));
      const next = assignFamilyIds(saved.data.map(toDraft));
      setDrafts(next);
      setExpandedFamilies(expandMatching(next, previousExpanded));
      setBaseline(familySnapshots(next));
      setDirty(false);
      setAdvancedOpen(false);
      toastOk("新制作单将使用本次媒体模型配置", "已保存");
    } catch (saveError) {
      const conflict = (saveError as ApiError).code === 409;
      if (conflict) setCatalogVersion(null);
      const message = conflict ? "媒体目录已更新。本地草稿已保留，可在 JSON 批量编辑中复制后重新读取。" : errorMessage(saveError);
      setError(message);
      toastErr(message, "保存失败");
    } finally {
      setBusy(false);
    }
  };

  const openJson = (): void => {
    if (!advancedOpen && !jsonText) {
      try {
        setJsonText(JSON.stringify(drafts.map(toApiModel), null, 2));
        setJsonError("");
      } catch (formatError) {
        setJsonError(errorMessage(formatError));
      }
    }
    setAdvancedOpen((previous) => !previous);
  };

  const importJson = (): void => {
    try {
      const imported = assignFamilyIds(draftsFromJson(jsonText));
      setDrafts(imported);
      setDirty(true);
      setError("");
      setJsonError("");
      toastOk(`已导入 ${imported.length} 个模型，请点击「保存配置」`, "已导入");
    } catch (importError) {
      setJsonError(errorMessage(importError));
    }
  };

  const videoCount = useMemo(() => drafts.filter((draft) => draft.kind === "video").length, [drafts]);
  const imageCount = drafts.length - videoCount;
  const upstreamCount = useMemo(() => new Set(drafts.map((draft) => familyKey({ ...draft, imageTask: undefined }))).size, [drafts]);
  const families = useMemo(() => groupFamilies(drafts), [drafts]);
  const providerOptions = useMemo(() => [
    { value: "", label: "选择供应商…" },
    ...providers.map((provider) => ({
      value: provider.id,
      label: provider.enabled ? provider.name : `${provider.name}（已停用）`,
    })),
  ], [providers]);
  const providerNameMap = useMemo(() => {
    const map = new Map<string, string>();
    for (const provider of providers) {
      map.set(provider.id, provider.enabled ? provider.name : `${provider.name}（已停用）`);
    }
    return map;
  }, [providers]);

  const providerNameOf = useCallback(
    (providerId: string): string => providerNameMap.get(providerId) ?? providerId,
    [providerNameMap],
  );
  const summaries = useMemo(() => new Map(
    families.map((family) => {
      const tiers = family.indexes.map((index) => drafts[index]);
      return [family.id, {
        tiers,
        missing: tiers.filter((tier) => tier.billingUnit === "token"
          ? previewMicro(tier.tokenPriceCredits) <= 0
          : previewMicro(tier.priceCredits) <= 0).length,
        conflicted: sharedConflicts(tiers).length > 0,
        change: familyChange(tiers, family.id, baseline),
      }] as const;
    }),
  ), [families, drafts, baseline]);
  const attentionCount = [...summaries.values()].filter(
    (summary) => summary.missing > 0 || summary.conflicted || summary.change !== "unchanged",
  ).length;
  const changedCount = [...summaries.values()].filter(
    (summary) => summary.change !== "unchanged",
  ).length;
  // 基线里按 id 或身份都认不回的卡片视为已删除。
  const liveKeys = new Set(
    families.map((family) =>
      familyKeyOf(family.indexes.map((index) => drafts[index])),
    ),
  );
  const removedCount = Object.entries(baseline).filter(
    ([id, snapshot]) => !summaries.has(id) && !liveKeys.has(snapshot.key),
  ).length;
  const visibleFamilies = families.filter((family) => {
    const summary = summaries.get(family.id);
    if (!summary?.tiers.length) return false;
    if (kindFilter !== "all" && summary.tiers[0].kind !== kindFilter) return false;
    if (
      attentionOnly &&
      summary.missing === 0 &&
      !summary.conflicted &&
      summary.change === "unchanged"
    ) return false;
    return matchesQuery(
      summary.tiers,
      query.trim(),
      providerNameOf(summary.tiers[0].providerId),
      summary.tiers[0].adapter ?? "ark",
    );
  });
  const allVisibleExpanded = visibleFamilies.length > 0 &&
    visibleFamilies.every((family) => expandedFamilies.has(family.id));
  const filtered = visibleFamilies.length !== families.length;
  const changeSummary = [
    dirty ? "有未保存修改" : "配置已同步",
    ...(changedCount ? [`${changedCount} 张卡片已改动`] : []),
    ...(removedCount ? [`${removedCount} 张已删除`] : []),
  ].join(" · ");

  const tokonFlashProvider = providers.find(isTokonSeedanceFlashProvider);
  const toapisProviders = providers.filter(isToapisProvider);
  const bananaBound = new Set(drafts.filter(nanoBananaMode).map((draft) => draft.providerId));
  const bananaProviders = toapisProviders.filter((provider) => !bananaBound.size || bananaBound.has(provider.id));
  const tokonProviders = providers.filter(isTokonSeedanceProvider);
  const tokeneasyProviders = providers.filter((provider) => {
    try {
      return provider.enabled && new URL(provider.baseUrl).hostname === "api.tokeneasy.com.cn";
    } catch {
      return false;
    }
  });
  const tokeneasyPreset = TOKENEASY_SEEDANCE_25_FLASH_PRESETS[0];
  const tokeneasyBoundIds = new Set(drafts.filter((draft) => draft.adapter === "tokeneasy" && draft.upstreamModel === tokeneasyPreset.upstreamModel && tokeneasyPreset.tiers.some((tier) => tier.id === draft.id)).map((draft) => draft.providerId));
  const tokeneasyCandidates = tokeneasyBoundIds.size ? tokeneasyProviders.filter((provider) => tokeneasyBoundIds.has(provider.id)) : tokeneasyProviders;
  const presetActions: { key?: string; label: string; title: string; run: () => void }[] = [
    ...(["seedance", "seedance25", "seedance26", "seedance26flash"] as const).flatMap((family) => {
      const preset = TOKON_SEEDANCE_PRESETS[family];
      const tokon26 = tokonSeedance26Preset(preset.upstreamModel);
      // 不同分组的密钥可以共用一个站点；补档沿用本系列渠道，首次添加时由管理员选择同址渠道。
      const boundIds = new Set(drafts.filter((draft) =>
        draft.kind === "video" && (draft.adapter ?? "ark") === "ark" &&
        draft.upstreamModel.trim() === preset.upstreamModel && (tokon26 || preset.tiers.some((tier) => tier.id === draft.id)),
      ).map((draft) => draft.providerId));
      const candidates = tokonProviders.filter((provider) => provider.enabled &&
        (tokon26 || provider.name !== TOKON_SEEDANCE_25_FLASH_PROVIDER) &&
        (!boundIds.size || boundIds.has(provider.id)));
      return (candidates.length ? candidates : [undefined]).map((provider) => ({
        key: `tokon-${family}-${provider?.id ?? ""}`,
        label: candidates.length > 1 ? `${preset.name} · ${provider?.name}` : preset.name,
        title: `加入 ${preset.name} 的 ${preset.tiers.map((tier) => tier.resolution).join(" / ")} 档位${tokon26 ? "（Seedance9折Neptune，4–30 秒）" : ""}并预填${preset.billingUnit === "second" ? "每秒成本和售价" : " 30% 毛利售价"}`,
        run: () => addVideoPresets("tokon", family, provider?.id),
      }));
    }),
    {
      label: TOKON_SEEDANCE_PRESETS.seedance25flash.name,
      title: "加入 Seedance9折Neptune 专用渠道的 480p / 720p 档位并预填每秒成本和售价",
      run: () => addVideoPresets("tokon", "seedance25flash", tokonFlashProvider?.id),
    },
    ...TOKON_HAPPYWAN_PRESETS.map((preset) => ({
      label: preset.name,
      title: `添加 ${preset.name} 的 480p / 720p / 1080p 档位，参考视频和成片分别按秒计费`,
      run: () => addHappyWanModels(preset),
    })),
    {
      label: "Seedance 2.0",
      title: "补齐 mini / fast / 基础版的 Seedance 2.0 档位",
      run: () => addVideoPresets("ark"),
    },
    {
      label: "火山 Seedance 2.5",
      title: "加入火山 Seedance 2.5 的 480p / 720p / 1080p Token 计费档位（输出 4–30 秒，参考视频最高 30 秒），请填写费率",
      run: () => addVideoPresets("ark", "seedance25"),
    },
    {
      label: "火山 Seedance 2.5 Flash",
      title: "加入 Seedance 2.5 Flash 的 480p / 720p 档位（4–30 秒）",
      run: () => addVideoPresets("ark", "seedance25flash"),
    },
    ...(tokeneasyCandidates.length ? tokeneasyCandidates : [undefined]).map((provider) => ({
      key: `tokeneasy-seedance25flash-${provider?.id ?? ""}`,
      label: tokeneasyCandidates.length > 1 ? `${tokeneasyPreset.name} · ${provider?.name}` : tokeneasyPreset.name,
      title: "加入 TokenEasy Seedance 2.5 Flash 的 480p / 720p Token 计费档位并预填售价",
      run: () => addVideoPresets("tokeneasy", "seedance25flash", provider?.id),
    })),
    {
      label: "ToAPIs Seedance 2.0",
      title: "加入 ToAPIs 的 mini / fast / 标准版八档，请确认供应商并填写价格",
      run: () => addVideoPresets("toapis"),
    },
    {
      label: "ToAPIs Seedance 2.5",
      title: "加入 Seedance 2.5 的 480p / 720p / 1080p token 计费档位（4–30 秒）",
      run: () => addVideoPresets("toapis", "seedance25"),
    },
    {
      label: "ToAPIs Seedance 2.5 Ext",
      title: "加入 Seedance 2.5 Ext 720p 按次计费档位（4–14 秒 / 15–30 秒两档）",
      run: () => addVideoPresets("toapis", "seedance25ext"),
    },
    {
      label: "ToAPIs MiniMax H3",
      title: "加入 MiniMax H3 / Max / Max Turbo 三款六档，请确认供应商并填写价格",
      run: () => addVideoPresets("toapis", "minimax"),
    },
    {
      label: "ToAPIs Kling 4.0",
      title: "加入 Kling 4.0 的 720p / 1080p 档位（3–30 秒，含视频参考价格）",
      run: () => addVideoPresets("toapis", "kling"),
    },
    {
      label: "ToAPIs Wan 3.0 / Prime",
      title: "加入 Wan 3.0 与 Prime 两款六档（2–30 秒，按秒计费），预填成本与售价",
      run: () => addVideoPresets("toapis", "wan"),
    },
    {
      label: "ToAPIs MAGI-2",
      title: "加入 MAGI-2 1080p 档位（4–30 秒，按秒计费，含图片/视频/音频多模态参考）",
      run: () => addVideoPresets("toapis", "magi"),
    },
    {
      label: "ToAPIs GPT Image",
      title: "加入 GPT Image 2 / 2.5 Flare / Sunburst 三款九档，请确认供应商地址并填写每张价格",
      run: () => addToapisImageModels("GPT Image", toapisProviders[0]?.id),
    },
    ...(bananaProviders.length ? bananaProviders : [undefined]).map((provider) => ({
      key: `nano-banana-3-${provider?.id}`,
      label: bananaProviders.length > 1 ? `ToAPIs Nano Banana 3 · ${provider?.name}` : "ToAPIs Nano Banana 3",
      title: "加入生成与编辑、位图分层、分层 SVG 和批量超分四种模式，共 13 个独立计价档位",
      run: () => addToapisImageModels("Nano Banana 3", provider?.id),
    })),
    {
      label: "Seedream 图像",
      title: "加入 Seedream 5.0 Pro / Flash / Lite / 4.5 / 4.0 图片模型",
      run: addSeedreamModels,
    },
    {
      label:"Seedream 5.5",
      title:"加入支持透明图片、图层拆分和文字识别的 Seedream 5.5",
      run:addSeedream55Model,
    },
  ];
  const presetsDisabled = loading || busy || providers.length === 0;

  return (
    <div>
      <header className="page-head">
        <div>
          <p className="eyebrow">接入 / 媒体创作</p>
          <PageTitle icon={Clapperboard}>媒体模型</PageTitle>
        </div>
        <span className="readout">
          {loading
            ? "加载中…"
            : `${upstreamCount} 个上游模型 · ${videoCount} 视频档位 · ${imageCount} 图片档位`}
        </span>
      </header>

      <div className="page-tabs" role="tablist" aria-label="媒体模型页面分区">
        {MEDIA_SECTIONS.map((item) => (
          <button
            key={item.id}
            id={`media-tab-${item.id}`}
            type="button"
            role="tab"
            className="page-tab"
            aria-selected={section === item.id}
            aria-controls={`media-panel-${item.id}`}
            tabIndex={section === item.id ? 0 : -1}
            onClick={() => selectSection(item.id)}
            onKeyDown={(event) => {
              const step = event.key === "ArrowRight" ? 1 : event.key === "ArrowLeft" ? -1 : 0;
              if (!step) return;
              event.preventDefault();
              const index = MEDIA_SECTIONS.findIndex((entry) => entry.id === section);
              const next = MEDIA_SECTIONS[(index + step + MEDIA_SECTIONS.length) % MEDIA_SECTIONS.length];
              selectSection(next.id);
              document.getElementById(`media-tab-${next.id}`)?.focus();
            }}
          >
            {item.label}
            {item.id === "reconcile" && pendingReconcile > 0 ? (
              <span className="page-tab-count">{pendingReconcile}</span>
            ) : null}
          </button>
        ))}
      </div>

      <div
        id="media-panel-models"
        role="tabpanel"
        aria-labelledby="media-tab-models"
        hidden={section !== "models"}
      >
        <Notice k="计费口径">
          同一模型的不同图片任务分卡配置，每个分辨率档位独立定价。图片按张计价，1 credit = ¥1。视频按秒、按次或按 Token 结算。Token 模型按供应商返回的实际用量结算，按次模型默认固定售价，设置时长分档后按实际输出时长选档。镜头时长取决于模型，Seedance 2.0 支持 4–15 秒，Seedance 2.5 和 2.6 支持 4–30 秒。
        </Notice>
        {!loading && providers.length === 0 ? (
          <Notice
            k="缺少上游供应商"
            action={{ href: "#/providers", label: "去配置" }}
          >
            媒体模型需要先绑定一个上游供应商，请先在「上游供应商」中创建并填入对应的完整 API 前缀与密钥。
          </Notice>
        ) : null}
        {error ? (
          <Notice tone="stop" k="操作未完成">
            {error}
          </Notice>
        ) : null}

        <section className="pane d1">
          <div className="pane-h">
            <h2>模型清单</h2>
            <div className="form-row">
              <button
                className="btn btn-ghost btn-sm"
                type="button"
                aria-expanded={presetsOpen}
                aria-controls="media-presets"
                onClick={() => setPresetsOpen((previous) => !previous)}
                disabled={loading || busy}
                title="按供应商预设批量补齐图片和视频模型的分辨率档位"
              >
                {presetsOpen ? "收起预设" : "从预设添加"}
              </button>
              <button
                className="btn btn-ghost btn-sm"
                type="button"
                onClick={openJson}
                disabled={loading || busy}
              >
                <Glyph icon={FileJson} size={14} strokeWidth={2} />
                {advancedOpen ? "收起 JSON" : "JSON 批量编辑"}
              </button>
              <button
                className="btn btn-sm"
                type="button"
                onClick={addModel}
                disabled={loading || busy}
              >
                <Glyph icon={Plus} size={14} strokeWidth={2} />
                新增模型
              </button>
            </div>
          </div>

          {presetsOpen ? (
            <div className="pane-b media-presets" id="media-presets">
              <span className="readout">预设会追加尚未存在的分辨率价格条目，已存在的条目保持不动；保存前请核对各档成本和售价。</span>
              <div className="preset-actions">
                {presetActions.map((preset) => (
                  <button
                    key={preset.key ?? preset.label}
                    className="btn btn-ghost btn-sm"
                    type="button"
                    disabled={presetsDisabled}
                    title={
                      providers.length === 0
                        ? "请先创建上游供应商"
                        : preset.title
                    }
                    onClick={preset.run}
                  >
                    {preset.label}
                  </button>
                ))}
              </div>
            </div>
          ) : null}

          {!loading && drafts.length > 0 ? (
            <div className="pane-b media-filter-bar">
              <input
                className="input media-search"
                type="search"
                aria-label="搜索媒体模型"
                placeholder="搜索模型名、上游模型 ID 或供应商…"
                value={query}
                onChange={(event) => setQuery(event.target.value)}
              />
              <div className="choice-row">
                {([
                  ["all", `全部 ${families.length}`],
                  ["video", `视频 ${families.filter((family) => summaries.get(family.id)?.tiers[0]?.kind === "video").length}`],
                  ["image", `图片 ${families.filter((family) => summaries.get(family.id)?.tiers[0]?.kind === "image").length}`],
                ] as const).map(([value, label]) => (
                  <button
                    key={value}
                    className={"choice-chip" + (kindFilter === value ? " selected" : "")}
                    type="button"
                    aria-pressed={kindFilter === value}
                    onClick={() => setKindFilter(value)}
                  >
                    {label}
                  </button>
                ))}
                <button
                  className={"choice-chip" + (attentionOnly ? " selected" : "")}
                  type="button"
                  aria-pressed={attentionOnly}
                  title="只看缺价、共享配置冲突或本次改动过的卡片"
                  onClick={() => setAttentionOnly((previous) => !previous)}
                >
                  待处理 {attentionCount}
                </button>
              </div>
              <div className="media-list-actions">
                <span className="readout">
                  {filtered ? `${visibleFamilies.length} / ${families.length} 张` : `${families.length} 张卡片`}
                </span>
                <button
                  className="btn btn-ghost btn-sm"
                  type="button"
                  disabled={visibleFamilies.length === 0}
                  onClick={() => {
                    setExpandedFamilies(
                      allVisibleExpanded
                        ? new Set()
                        : new Set(visibleFamilies.map((family) => family.id)),
                    );
                  }}
                >
                  {allVisibleExpanded ? "全部收起" : "全部展开"}
                </button>
              </div>
            </div>
          ) : null}

          <div className="pane-b media-list-body">
            {loading ? (
              <p className="readout">正在加载媒体模型与供应商…</p>
            ) : drafts.length === 0 ? (
              <div className="empty" style={{ margin: "8px auto 0" }}>
                <h2>还没有媒体模型</h2>
                <p>
                  添加后，客户端媒体创作页才会出现对应的视频或图片模型。
                  <br />
                  按模型和任务分别配置，在卡片内设置各分辨率档位的价格。
                </p>
                <button className="btn" type="button" onClick={addModel}>
                  新增第一个模型
                </button>
              </div>
            ) : visibleFamilies.length === 0 ? (
              <div className="empty" style={{ margin: "8px auto 0" }}>
                <h2>没有匹配的卡片</h2>
                <p>换个关键词，或清空类型与「待处理」筛选。</p>
                <button
                  className="btn btn-ghost"
                  type="button"
                  onClick={() => {
                    setQuery("");
                    setKindFilter("all");
                    setAttentionOnly(false);
                  }}
                >
                  清空筛选
                </button>
              </div>
            ) : (
              <div className="media-family-list">
                {visibleFamilies.map((family) => {
                  const summary = summaries.get(family.id);
                  const lead = summary?.tiers[0];
                  const seedreamGroup = lead?.tokonSeedream ? TOKON_SEEDREAM_IMAGE_MODELS.get(lead.upstreamModel)?.provider : undefined;
                  const happyWan = lead && isTokonHappyWanAdapter(lead) ? tokonHappyWanPreset(lead.id) : undefined;
                  const matchingProviders = seedreamGroup
                    ? providers.filter((provider) => isTokonSeedreamProvider(provider, seedreamGroup)).map((provider) => provider.id)
                    : happyWan
                      ? providers.filter((provider) => isTokonHappyWanProvider(provider, happyWan.providerName)).map((provider) => provider.id)
                      : lead && tokonSeedance26Preset(lead.upstreamModel) ? tokonProviders.map((provider) => provider.id)
                      : lead && isTokonSeedance25Flash(lead.upstreamModel) ? [tokonFlashProvider?.id] : undefined;
                  return (
                    <MediaFamilyCard
                      key={family.id}
                      familyId={family.id}
                      indexes={family.indexes}
                      drafts={drafts}
                      providerOptions={matchingProviders
                        ? providerOptions.filter((option) => !option.value || matchingProviders.includes(option.value))
                        : providerOptions.filter((option) => !providers.some((provider) => provider.id === option.value && TOKON_HAPPYWAN_PROVIDERS.some((name) => name === provider.name)))}
                      providerModels={providerModels}
                      fetchingProvider={fetchingProvider}
                      busy={busy}
                      providerName={
                        summary?.tiers[0] ? providerNameOf(summary.tiers[0].providerId) : ""
                      }
                      missingCount={summary?.missing ?? 0}
                      conflicted={summary?.conflicted ?? false}
                      change={summary?.change ?? "unchanged"}
                      expanded={expandedFamilies.has(family.id)}
                      onToggle={() => toggleFamily(family.id)}
                      onUpdateTier={updateTier}
                      onUpdateFamily={updateFamily}
                      onUpdateName={updateFamilyName}
                      onUpdateKind={updateFamilyKind}
                      onUpdateUpstream={updateUpstreamModel}
                      onAddTier={addTier}
                      onRemoveTier={removeTier}
                      onRemoveFamily={removeFamily}
                      onFetchModels={(providerId) => void fetchModels(providerId, family.indexes)}
                    />
                  );
                })}
              </div>
            )}

            {!loading ? (
              // 底部常驻保存条：卡片再长也不必滚回清单末尾才能保存。
              <div className={"media-save-bar" + (dirty ? " is-dirty" : "")}>
                <button
                  className="btn"
                  type="button"
                  disabled={busy || !dirty || !catalogVersion}
                  onClick={() => void save()}
                >
                  {busy ? "保存中…" : "保存配置"}
                </button>
                <button
                  className="btn btn-ghost"
                  type="button"
                  disabled={busy || (!dirty && !!catalogVersion)}
                  onClick={() => {
                    void load(expandedKeysOf(drafts, expandedFamilies));
                  }}
                >
                  {dirty ? "放弃修改" : "重新读取"}
                </button>
                <span className="readout">{changeSummary} · 价格版本只影响新制作单</span>
              </div>
            ) : null}
          </div>

          {advancedOpen ? (
            <div
              className="pane-b"
              style={{ borderTop: "1px solid var(--line-soft)" }}
            >
              <div
                className="form-row"
                style={{ justifyContent: "space-between", marginBottom: 10 }}
              >
                <span className="readout">批量导入后仍需点击「保存配置」</span>
                <div className="form-row">
                  <button
                    className="btn btn-ghost btn-sm"
                    type="button"
                    onClick={() => {
                      try {
                        setJsonText(
                          JSON.stringify(drafts.map(toApiModel), null, 2),
                        );
                        setJsonError("");
                      } catch (formatError) {
                        setJsonError(errorMessage(formatError));
                      }
                    }}
                  >
                    载入当前配置
                  </button>
                  <button
                    className="btn btn-ghost btn-sm"
                    type="button"
                    onClick={() => {
                      setJsonText(exampleJson(providers[0]?.id ?? ""));
                      setJsonError("");
                    }}
                  >
                    填入示例
                  </button>
                  <button
                    className="btn btn-sm"
                    type="button"
                    disabled={!jsonText.trim()}
                    onClick={importJson}
                  >
                    从 JSON 导入
                  </button>
                </div>
              </div>
              {jsonError ? <Notice tone="stop">{jsonError}</Notice> : null}
              <textarea
                className="media-json"
                aria-label="媒体模型 JSON"
                spellCheck={false}
                value={jsonText}
                onChange={(event) => {
                  setJsonText(event.target.value);
                  setJsonError("");
                }}
              />
            </div>
          ) : null}
        </section>
      </div>

      <div
        id="media-panel-source"
        role="tabpanel"
        aria-labelledby="media-tab-source"
        hidden={section !== "source"}
      >
        {mountedTabs.source ? (
          <>
            <SourceParserStatus />
            <ReferencePricing />
          </>
        ) : null}
      </div>

      <div
        id="media-panel-reconcile"
        role="tabpanel"
        aria-labelledby="media-tab-reconcile"
        hidden={section !== "reconcile"}
      >
        {mountedTabs.reconcile ? (
          <MediaReconciliation onPendingCount={setPendingReconcile} />
        ) : null}
      </div>

      <div
        id="media-panel-audio"
        role="tabpanel"
        aria-labelledby="media-tab-audio"
        hidden={section !== "audio"}
      >
        {mountedTabs.audio ? <BatchAudio providers={providers} /> : null}
      </div>
    </div>
  );
}

const MediaFamilyCard = memo(function MediaFamilyCard({
  familyId,
  indexes,
  drafts,
  providerOptions,
  providerModels,
  fetchingProvider,
  busy,
  providerName,
  missingCount,
  conflicted,
  change,
  expanded,
  onToggle,
  onUpdateTier,
  onUpdateFamily,
  onUpdateName,
  onUpdateKind,
  onUpdateUpstream,
  onAddTier,
  onRemoveTier,
  onRemoveFamily,
  onFetchModels,
}: {
  familyId: string;
  indexes: number[];
  drafts: MediaModelDraft[];
  providerOptions: { value: string; label: string }[];
  providerModels: Record<string, string[]>;
  fetchingProvider: string;
  busy: boolean;
  /** 折叠清单上展示的供应商名与状态摘要，均由整张卡片汇总。 */
  providerName: string;
  missingCount: number;
  conflicted: boolean;
  change: FamilyChange;
  expanded: boolean;
  onToggle: () => void;
  onUpdateTier: (index: number, patch: Partial<MediaModelDraft>) => void;
  onUpdateFamily: (indexes: number[], patch: Partial<MediaModelDraft>) => void;
  onUpdateName: (indexes: number[], name: string) => void;
  onUpdateKind: (indexes: number[], kind: "image" | "video") => void;
  onUpdateUpstream: (indexes: number[], value: string) => void;
  onAddTier: (indexes: number[], resolution: string) => void;
  onRemoveTier: (index: number) => void;
  onRemoveFamily: (indexes: number[]) => void;
  onFetchModels: (providerId: string) => void;
}) {
  const lead = drafts[indexes[0]];
  const [previewTier, setPreviewTier] = useState(lead.resolutions[0] ?? "");
  const [previewDuration, setPreviewDuration] = useState(PREVIEW_PLACEHOLDER);
  if (!lead) return null;

  const isVideo = lead.kind === "video";
  const hasTiers = hasResolutionTiers(lead);
  const isToapis = lead.adapter === "toapis";
  const banana = nanoBananaMode(lead);
  const isTokeneasy = lead.adapter === "tokeneasy";
  const tokonFlash = isTokonSeedance25Flash(lead.upstreamModel);
  const tokon26 = tokonSeedance26Preset(lead.upstreamModel);
  const tokonHappyWan = isTokonHappyWanAdapter(lead);
  const happyWan = tokonHappyWan ? tokonHappyWanPreset(lead.id) : undefined;
  const tokonSeedream = lead.tokonSeedream ? TOKON_SEEDREAM_IMAGE_MODELS.get(lead.upstreamModel) : undefined;
  const imagePricing = lead.imagePricing;
  const tokonBudget = tokonSeedream && imagePricing?.outputTiers.length ? previewTokonSeedreamBudget(lead, imagePricing) : undefined;
  const imagePriceRows = imagePricing ? [
    {
      label: imagePricing.freeInputs === 1 ? "参考图（首张免费）" : "参考图",
      costCredits: imagePricing.inputCostCredits,
      priceCredits: imagePricing.inputPriceCredits,
    },
    ...imagePricing.outputTiers.map((tier, index) => {
      const bound = (pixels: number) => `${pixels / 1_000_000}M`;
      const previous = imagePricing.outputTiers[index - 1];
      const range = previous ? `${bound(previous.maxPixels)}–${bound(tier.maxPixels)}` : `≤ ${bound(tier.maxPixels)}`;
      return { ...tier, label: tokonSeedream?.freeReferences ? "输出图" : `输出 ${range} 像素` };
    }),
  ] : [];
  const arkSeedance25 = !isToapis && !isTokeneasy && isArkSeedance25(lead.upstreamModel);
  const arkSeedance25Flash = arkSeedance25 && isArkSeedance25Flash(lead.upstreamModel);
  const arkLongReference = arkSeedance25 || tokonFlash || tokon26;
  const seedanceLongReference = arkLongReference ||
    (isToapis && (lead.upstreamModel.trim() === "seedance-2-5" || lead.upstreamModel.trim() === "seedance-2.5-ext"));
  const minimax = isToapis ? minimaxCapability(lead.upstreamModel.trim()) : undefined;
  const kling = isToapis && lead.upstreamModel.trim() === "kling-4.0";
  const wan = isToapis && isWanModel(lead.upstreamModel);
  const magi = isToapis && isMagiModel(lead.upstreamModel);
  const resolutions = modelResolutions(lead);
  const name = familyNameOf(lead);
  const tiers = indexes.map((index) => drafts[index]);
  const enabled = tiers.every((tier) => tier.enabled !== false);
  const preview =
    tiers.find((draft) => tierLabel(draft) === previewTier) ??
    lead;
  const maxAllowedDuration = tokonHappyWan ? TOKON_HAPPYWAN_MAX_DURATION : 30;
  const minDuration = Math.max(
    happyWan?.minDuration ?? tokon26?.minDuration ?? 2,
    Math.min(maxAllowedDuration, Number.parseInt(lead.minDuration, 10) || DEFAULT_MIN_DURATION),
  );
  const maxDuration = Math.max(
    minDuration,
    Math.min(maxAllowedDuration, Number.parseInt(lead.maxDuration, 10) || DEFAULT_MAX_DURATION),
  );
  const legacyTiers = tiers.filter((draft) => draft.legacyDurations !== undefined);
  const conflicts = sharedConflicts(tiers);
  const legacyDurations = preview.legacyDurations;
  const duration = legacyDurations?.length
    ? (legacyDurations.includes(previewDuration) ? previewDuration : legacyDurations[0])
    : Math.min(maxDuration, Math.max(minDuration, previewDuration));
  const previewBand = preview.billingUnit === "request"
    ? preview.requestPriceTiers?.find((band) => {
        const bandMin = Number.parseInt(band.minDuration, 10);
        const bandMax = Number.parseInt(band.maxDuration, 10);
        return Number.isInteger(bandMin) && Number.isInteger(bandMax) && duration >= bandMin && duration <= bandMax;
      })
    : undefined;
  const saleMicro = previewMicro(previewBand?.priceCredits ?? preview.priceCredits);
  const tokenSaleMicro = previewMicro(preview.tokenPriceCredits);
  const total = preview.billingUnit === "request"
    ? (saleMicro > 0 ? trimNumber(saleMicro / MICRO_CREDITS_PER_CREDIT) : "—")
    : preview.billingUnit === "token"
      ? "按实际 Token 结算"
      : (saleMicro > 0 ? trimNumber((saleMicro * duration) / MICRO_CREDITS_PER_CREDIT) : "—");
  const reference = preview.videoReference?.enabled ? preview.videoReference : null;
  const referenceSecondPrice = usesTokonReferenceSecondPrice(preview);
  const showReferenceTokenColumns = tiers.some((tier) => tier.videoReference?.enabled && !usesTokonReferenceSecondPrice(tier));
  const previewIndex = indexes[tiers.indexOf(preview)];
  const referenceCost = previewMicro(reference?.tokenCostCredits);
  const referencePrice = previewMicro(reference?.tokenPriceCredits);
  const referenceMargin =
    referencePrice > 0
      ? `${(((referencePrice - referenceCost) / referencePrice) * 100).toFixed(1)}%`
      : "—";
  const unusedResolutions = resolutions.filter(
    (resolution) => !tiers.some((draft) => draft.resolutions.includes(resolution)),
  );
  const providerCacheKey = `${lead.adapter ?? "ark"}:${lead.kind}:${lead.providerId}`;
  const fetchedModels = lead.providerId ? providerModels[providerCacheKey] : undefined;

  return (
    <article
      className={"model-card media-family-card" + (expanded ? " is-expanded" : "")}
      id={`media-family-${familyId}`}
    >
      {/* 折叠态的一行摘要：卡片再多也只占一行，点摘要行或标题即可展开编辑。 */}
      <div className="media-summary-row">
        <button
          className="media-summary-toggle"
          type="button"
          aria-expanded={expanded}
          aria-controls={`media-family-body-${familyId}`}
          onClick={onToggle}
        >
          <span className="media-summary-caret" aria-hidden="true">
            {expanded ? "▾" : "▸"}
          </span>
          <span className="media-summary-name" title={name}>{name}</span>
          <Chip tone={isVideo ? "info" : "mute"}>{isVideo ? "视频" : "图片"}</Chip>
          <span className="media-summary-adapter">{ADAPTER_OPTIONS.find((option) => option.value === (lead.adapter ?? "ark"))?.label ?? lead.adapter}</span>
          <span className="media-summary-provider" title={providerName}>{providerName || "未选供应商"}</span>
          <span className="media-summary-upstream" title={lead.upstreamModel}>
            {lead.upstreamModel || "未绑定上游模型"}
          </span>
          <span className="media-summary-tiers">
            {hasTiers
              ? tiers.flatMap((tier) => {
                  const label = tier.resolutions[0] ?? "档位";
                  const bands = tier.billingUnit === "request" ? tier.requestPriceTiers ?? [] : [];
                  if (bands.length) {
                    // 按次分档必须逐档展示，否则摘要看起来仍像单一固定价。
                    return bands.map((band, bandIndex) => {
                      const bandPrice = previewMicro(band.priceCredits);
                      const bandLabel = `${label} ${band.minDuration}–${band.maxDuration}s`;
                      return (
                        <span
                          key={`${label}-${bandIndex}`}
                          className={"media-tier-pill" + (bandPrice > 0 ? "" : " is-missing")}
                          title={bandPrice > 0 ? `${bandLabel}：售价 ${band.priceCredits} credit/req` : `${bandLabel} 尚未配置售价`}
                        >
                          {bandLabel}
                          <em>{bandPrice > 0 ? `${band.priceCredits}/req` : "缺价"}</em>
                        </span>
                      );
                    });
                  }
                  const tierPrice = previewMicro(tier.billingUnit === "token" ? tier.tokenPriceCredits : tier.priceCredits);
                  const tierPriceValue = tier.billingUnit === "token" ? tier.tokenPriceCredits : tier.priceCredits;
                  const tierUnit = tier.billingUnit === "token"
                    ? "1M token"
                    : tier.billingUnit === "request" ? "req" : isVideo ? "秒" : "张";
                  return [(
                    <span
                      key={label}
                      className={"media-tier-pill" + (tierPrice > 0 ? "" : " is-missing")}
                      title={tierPrice > 0 ? `${label}：售价 ${tierPriceValue} credit/${tierUnit}` : `${label} 档尚未配置售价`}
                    >
                      {label}
                      <em>{tierPrice > 0 ? `${tierPriceValue}/${tierUnit}` : "缺价"}</em>
                    </span>
                  )];
                })
              : <span className="media-tier-pill">按张计价</span>}
          </span>
          <span className="media-summary-state">
            {change !== "unchanged" ? (
              <span className="media-change-tag">{change === "new" ? "新增" : "已修改"}</span>
            ) : null}
            {conflicted ? (
              <Chip tone="stop">共享配置冲突</Chip>
            ) : missingCount > 0 ? (
              <Chip tone="stop">缺 {missingCount} 档价格</Chip>
            ) : !enabled ? (
              <Chip tone="mute">已停用</Chip>
            ) : (
              <Chip tone="ok">已配置</Chip>
            )}
          </span>
        </button>
        <div className="media-family-actions">
          <label className="media-model-enabled" title="保存配置后生效">
            启用
            <span className="switch">
              <input
                type="checkbox"
                role="switch"
                aria-label={`启用 ${name}`}
                checked={enabled}
                disabled={busy}
                onChange={(event) => onUpdateFamily(indexes, { enabled: event.target.checked })}
              />
              <i aria-hidden="true" />
            </span>
          </label>
          <button
            className="btn btn-ghost btn-sm"
            type="button"
            disabled={busy || !lead.providerId || fetchingProvider === providerCacheKey}
            title={
              lead.providerId
                ? "从上游供应商拉取可用模型列表"
                : "请先选择上游供应商"
            }
            onClick={() => onFetchModels(lead.providerId)}
          >
            {fetchingProvider === providerCacheKey ? "获取中…" : "获取模型列表"}
          </button>
          <button
            className="btn btn-danger btn-sm"
            type="button"
            disabled={busy}
            onClick={() => onRemoveFamily(indexes)}
          >
            删除
          </button>
        </div>
      </div>

      <div
        className="media-family-body"
        id={`media-family-body-${familyId}`}
        hidden={!expanded}
      >
      <div className="model-card-head media-family-head">
        <input
          className="input media-family-name"
          aria-label={`模型 ${name} 展示名称`}
          placeholder="如 Seedance 2.0 mini"
          value={stripTierSuffix(lead)}
          onChange={(event) => onUpdateName(indexes, event.target.value)}
        />
        <span className="readout">
          {tiers.length} 个档位 · 共享配置只填一次，保存时按每档一条模型下发
        </span>
      </div>

      <div className="media-shared-grid">
        <label className="field">
          <span className="field-label">类型</span>
          <Select
            ariaLabel={`模型 ${name} 类型`}
            value={lead.kind}
            disabled={busy || Boolean(tokonSeedream) || tokonHappyWan}
            onChange={(value) =>
              onUpdateKind(indexes, value === "image" ? "image" : "video")
            }
            options={KIND_OPTIONS}
          />
        </label>
        <label className="field">
          <span className="field-label">适配器</span>
          <Select
            ariaLabel={`模型 ${name} 适配器`}
            value={lead.adapter ?? "ark"}
            disabled={busy || Boolean(tokonSeedream) || tokonHappyWan}
            options={tokonHappyWan ? ADAPTER_OPTIONS : ADAPTER_OPTIONS.filter((option) => option.value !== "tokon-happywan")}
            onChange={(adapter) => onUpdateFamily(indexes, {
              adapter,
              ...(adapter !== "toapis" ? { imageTask: undefined } : {}),
              supportedAspectRatios: undefined,
              ...(adapter === "toapis" && lead.videoReference ? {
                videoReference: {
                  ...lead.videoReference, tokenCostCredits: "0", tokenPriceCredits: "0",
                },
              } : {}),
              ...(adapter === "tokeneasy" && lead.videoReference ? {
                videoReference: { ...lead.videoReference, maxAudioSeconds: "0" },
              } : {}),
            })}
          />
        </label>
        <label className="field">
          <span className="field-label">上游供应商</span>
          <Select
            ariaLabel={`模型 ${name} 上游供应商`}
            value={lead.providerId}
            onChange={(value) => onUpdateFamily(indexes, { providerId: value })}
            options={providerOptions}
          />
        </label>
        <div className="field media-upstream-field">
          <label className="field-label" htmlFor={`media-upstream-${familyId}`}>
            上游模型（真实模型 ID）
          </label>
          <input
            id={`media-upstream-${familyId}`}
            className="input num"
            aria-label={`模型 ${name} 上游模型`}
            placeholder="供应商已开通的模型"
            value={lead.upstreamModel}
            readOnly={Boolean(tokonSeedream) || tokonHappyWan}
            onChange={(event) => onUpdateUpstream(indexes, event.target.value)}
          />
          {fetchedModels !== undefined && !tokonSeedream && !tokonHappyWan ? (
            fetchedModels.length > 0 ? (
              <Select
                ariaLabel={`模型 ${name} 从供应商列表选择`}
                value={fetchedModels.includes(lead.upstreamModel) ? lead.upstreamModel : ""}
                onChange={(value) => onUpdateUpstream(indexes, value)}
                options={[
                  { value: "", label: `从 ${fetchedModels.length} 个模型中选择…` },
                  ...fetchedModels.map((modelID) => ({ value: modelID, label: modelID })),
                ]}
              />
            ) : (
              <span className="readout">供应商未返回模型，请手动填写</span>
            )
          ) : null}
        </div>
        {banana ? (
          <label className="field">
            <span className="field-label">图片任务</span>
            <Select
              ariaLabel={`模型 ${name} 图片任务`}
              value={banana.imageTask ?? "generate"}
              disabled={busy}
              onChange={(value) => {
                const mode = NANO_BANANA_MODES.find((item) => (item.imageTask ?? "generate") === value);
                if (mode) onUpdateFamily(indexes, { imageTask: mode.imageTask, supportedAspectRatios: undefined });
              }}
              options={NANO_BANANA_MODES.map((mode) => ({ value: mode.imageTask ?? "generate", label: mode.label }))}
            />
          </label>
        ) : null}
        <label className="field">
          <span className="field-label">价格版本</span>
          <input
            className="input num"
            aria-label={`模型 ${name} 价格版本`}
            placeholder="v1"
            value={lead.priceVersion}
            onChange={(event) =>
              onUpdateFamily(indexes, { priceVersion: event.target.value })
            }
          />
        </label>
        {isVideo ? (
          <div className="field">
            <span className="field-label">原生音频</span>
            {minimax || kling ? <span className="readout">由模型决定</span> : happyWan && !happyWan.audioToggle ? (
              <span className="readout" aria-label={`模型 ${name} 原生音频`}>始终生成</span>
            ) : <div className="choice-row">
              <button
                className={"choice-chip" + (lead.generateAudio ? " selected" : "")}
                type="button"
                disabled={busy}
                aria-label={`模型 ${name} 原生音频`}
                aria-pressed={lead.generateAudio}
                title="请求生成原生音频"
                onClick={() =>
                  onUpdateFamily(indexes, { generateAudio: !lead.generateAudio })
                }
              >
                生成音频
              </button>
            </div>}
          </div>
        ) : null}
        {happyWan ? (
          <div className="field">
            <span className="field-label">尾帧回传</span>
            <span className="readout" aria-label={`模型 ${name} 尾帧回传`}>
              {happyWan.returnLastFrame ? "可在画布开启" : "此渠道不回传"}
            </span>
          </div>
        ) : null}
        <div className="field">
          <span className="field-label">平台支持比例</span>
          <span className="readout" aria-label={`模型 ${name} 平台支持比例`}>
            {lead.supportedAspectRatios?.length
              ? lead.supportedAspectRatios.map((ratio) => ratio === "auto" ? "智能" : ratio).join(" / ")
              : "保存后由平台同步支持比例"}
          </span>
        </div>
        {seedanceLongReference || isTokeneasy || magi ? (
          <div className="field">
            <span className="field-label">参考素材上限</span>
            <span className="readout" aria-label={`模型 ${name} 参考素材上限`}>
              {magi ? "10 图 / 5 视频 / 5 音频 · 合计 20（4–30 秒）" : isTokeneasy ? "10 图 / 5 视频 · 合计 15（首帧与多模态参考）" : arkSeedance25Flash || tokonFlash || tokon26 === TOKON_SEEDANCE_PRESETS.seedance26flash ? "10 图 / 5 视频 / 5 音频 · 合计 20" : "30 图 / 10 视频 / 10 音频 · 合计 50"}
            </span>
          </div>
        ) : null}
      </div>

      {banana ? <p className="readout">{banana.detail}</p> : null}
      {minimax ? <Notice k="首尾帧画幅">
        首尾帧按输入图片自适应，画布所选固定比例可能被上游忽略；制作单仍按固定画幅合成。
        {lead.generateAudio ? <p>当前配置开启了不支持的音频开关，请在 JSON 中修正后保存。</p> : null}
      </Notice> : null}

      {conflicts.length > 0 ? (
        <Notice k="共享配置冲突">
          <p>以下字段在档位间不同：{conflicts.join("、")}。当前卡片展示的是首档配置。</p>
          <button
            className="btn btn-ghost btn-sm"
            type="button"
            disabled={busy}
            onClick={() => onUpdateFamily(indexes, sharedConfiguration(lead))}
          >
            将当前卡片配置应用到所有档位
          </button>
        </Notice>
      ) : null}

      {imagePricing ? <div className="table-scroll">
        <p className="readout">
          {isSeedream55(lead)
            ? "支持 1K / 1.5K / 2K、10 张参考图、透明 PNG、最多 100 张底图与图层及富文本 OCR。按实际输入图片和每张输出的像素分档计费。"
            : "支持 1K / 1.5K / 2K、10 张参考图。按实际输入和输出图片结算。"}
        </p>
        <table className="table">
          <thead><tr><th>图片计价项</th><th className="num">成本 credit/张</th><th className="num">售价 credit/张</th></tr></thead>
          <tbody>{imagePriceRows.map((row, index) => (
            <tr key={row.label}>
              <td>{row.label}</td>
              {(["costCredits", "priceCredits"] as const).map((field) => (
                <td className="num" key={field}>
                  <input
                    className="media-price-input num"
                    inputMode="decimal"
                    disabled={busy || (index === 0 && tokonSeedream?.freeReferences)}
                    aria-label={`${name} ${row.label} ${field === "costCredits" ? "成本" : "售价"}`}
                    value={row[field]}
                    onChange={(event) => {
                      const value = event.target.value;
                      const inputField = field === "costCredits" ? "inputCostCredits" : "inputPriceCredits";
                      onUpdateFamily(indexes, { imagePricing: index === 0
                        ? { ...imagePricing, [inputField]: value }
                        : { ...imagePricing, outputTiers: imagePricing.outputTiers.map((tier, tierIndex) =>
                            tierIndex === index - 1 ? { ...tier, [field]: value } : tier
                          ) } });
                    }}
                  />
                </td>
              ))}
            </tr>
          ))}</tbody>
        </table>
      </div> : null}

      <div className="table-scroll">
        <table className="table media-tier-table">
          <thead>
            <tr>
              <th aria-label="预览档位" />
              <th>档位</th>
              <th>平台模型 ID</th>
              <th>计费单位</th>
              <th className="num">成本（credit/单位）</th>
              <th className="num">售价 / 预算价（credit/单位）</th>
              {tiers.some((tier) => tier.billingUnit === "token") ? <>
                <th className="num">Token 成本 / 1M</th>
                <th className="num">Token 售价 / 1M</th>
              </> : null}
              {showReferenceTokenColumns ? <>
                <th className="num">输入视频 Token 成本 / 1M</th>
                <th className="num">输入视频 Token 售价 / 1M</th>
              </> : null}
              <th className="num">毛利</th>
              <th>状态</th>
              <th aria-label="操作" />
            </tr>
          </thead>
          <tbody>
            {indexes.map((index, row) => {
              const tier = drafts[index];
              if (!tier) return null;
              const label = hasTiers ? (tier.resolutions[0] ?? `档位 ${row + 1}`) : "单张";
              const selected = (tier.resolutions[0] ?? "") === (preview.resolutions[0] ?? "");
              const billingUnit = tier.billingUnit ?? "second";
              const ratesPerToken = billingUnit === "token";
              // 毛利率始终按当前实际结算口径计算：Token 模型使用 Token 售价/成本，
              // 按秒和按次模型使用单位售价/成本。此前新增 Token 计费时误将其直接隐藏为“—”。
              const price = tokonBudget?.priceMicro ?? previewMicro(ratesPerToken ? tier.tokenPriceCredits : tier.priceCredits);
              const cost = tokonBudget?.costMicro ?? previewMicro(ratesPerToken ? tier.tokenCostCredits : tier.costCredits);
              const editableReferenceTokens = tier.videoReference?.enabled && !usesTokonReferenceSecondPrice(tier) && (ratesPerToken || !isToapis);
              const billingUnitName = billingUnit === "token" ? "token" : billingUnit === "request" ? "次" : isVideo ? "秒" : "张";
              return (
                <tr key={`${familyId}-${index}`} className={selected ? "is-preview" : ""}>
                  <td>
                    <input
                      type="radio"
                      className="media-row-radio"
                      name={`media-preview-${familyId}`}
                      aria-label={`预览 ${label} 档`}
                      checked={selected}
                      onChange={() => setPreviewTier(hasTiers ? label : "")}
                    />
                  </td>
                  <td>
                    {hasTiers ? (
                      <Select
                        ariaLabel={`模型 ${name} 第 ${row + 1} 档分辨率`}
                        value={tier.resolutions[0] ?? ""}
                        disabled={tokonHappyWan}
                        onChange={(value) =>
                          onUpdateTier(index, { resolutions: [value], name: tierName(name, { ...tier, resolutions: [value] }) })
                        }
                        options={resolutions.map((resolution) => ({
                          value: resolution,
                          label: resolution,
                        }))}
                      />
                    ) : (
                      <span className="readout">按张计价</span>
                    )}
                  </td>
                  <td>
                    <input
                      className="media-id-input num"
                      aria-label={`模型 ${name} ${label} 平台模型 ID`}
                      placeholder="默认同上游"
                      value={tier.id}
                      readOnly={tokonHappyWan}
                      onChange={(event) => onUpdateTier(index, { id: event.target.value })}
                    />
                  </td>
                  <td>
                    {tokonSeedream || banana ? <span className="readout">按图</span> : <Select
                      ariaLabel={`模型 ${name} ${label} 计费单位`}
                      value={billingUnit}
                      disabled={busy}
                      onChange={(value) => onUpdateTier(index, {
                        billingUnit: value as MediaBillingUnit,
                        ...(value !== "request" ? { requestPriceTiers: undefined } : {}),
                        // 切换后隐藏的普通 Token 费率会导致 API 拒绝；旧参考费率还会覆盖新秒价。
                        ...(billingUnit === "token" && value !== "token" ? {
                          tokenCostCredits: "0", tokenPriceCredits: "0",
                          ...(tier.videoReference ? { videoReference: {
                            ...tier.videoReference, tokenCostCredits: "0", tokenPriceCredits: "0",
                          } } : {}),
                        } : {}),
                      })}
                      options={tokon26 ? BILLING_UNIT_OPTIONS.filter((option) => option.value === "token")
                        : tokonFlash || tokonHappyWan ? BILLING_UNIT_OPTIONS.filter((option) => option.value === "second") : BILLING_UNIT_OPTIONS}
                    />}
                  </td>
                  <td className="num">
                    <input
                      className="media-price-input num"
                      inputMode="decimal"
                      aria-label={`模型 ${name} ${label} 成本价`}
                      value={tokonBudget ? priceInputValue(cost) : tier.costCredits}
                      readOnly={Boolean(tokonBudget)}
                      onChange={(event) =>
                        onUpdateTier(index, { costCredits: event.target.value })
                      }
                    />
                  </td>
                  <td className="num">
                    <input
                      className="media-price-input num"
                      inputMode="decimal"
                      aria-label={billingUnit === "second"
                        ? `模型 ${name} ${label} 售价`
                        : `模型 ${name} ${label} 售价或预算参考 credit/${billingUnitName}`}
                      value={tokonBudget ? priceInputValue(price) : tier.priceCredits}
                      readOnly={Boolean(tokonBudget)}
                      onChange={(event) =>
                        onUpdateTier(index, { priceCredits: event.target.value })
                      }
                    />
                  </td>
                  {tiers.some((item) => item.billingUnit === "token") ? <>
                    <td className="num">
                      {ratesPerToken ? <input className="media-price-input num" inputMode="decimal" aria-label={`模型 ${name} ${label} Token 成本 credit/1M token`} value={tier.tokenCostCredits} disabled={busy} onChange={(event) => onUpdateTier(index, { tokenCostCredits: event.target.value })} /> : <span className="readout">—</span>}
                    </td>
                    <td className="num">
                      {ratesPerToken ? <input className="media-price-input num" inputMode="decimal" aria-label={`模型 ${name} ${label} Token 售价 credit/1M token`} value={tier.tokenPriceCredits} disabled={busy} onChange={(event) => onUpdateTier(index, { tokenPriceCredits: event.target.value })} /> : <span className="readout">—</span>}
                    </td>
                  </> : null}
                  {showReferenceTokenColumns ? <>
                    <td className="num">
                      {editableReferenceTokens ? <input className="media-price-input num" inputMode="decimal" aria-label={`模型 ${name} ${label} 输入视频 Token 成本 credit/1M token`} value={tier.videoReference?.tokenCostCredits ?? "0"} disabled={busy} onChange={(event) => onUpdateTier(index, { videoReference: { ...tier.videoReference!, tokenCostCredits: event.target.value } })} /> : <span className="readout">—</span>}
                    </td>
                    <td className="num">
                      {editableReferenceTokens ? <input className="media-price-input num" inputMode="decimal" aria-label={`模型 ${name} ${label} 输入视频 Token 售价 credit/1M token`} value={tier.videoReference?.tokenPriceCredits ?? "0"} disabled={busy} onChange={(event) => onUpdateTier(index, { videoReference: { ...tier.videoReference!, tokenPriceCredits: event.target.value } })} /> : <span className="readout">—</span>}
                    </td>
                  </> : null}
                  <td className="num media-margin">
                    {price > 0
                      ? `${(((price - cost) / price) * 100).toFixed(1)}%`
                      : "—"}
                  </td>
                  <td>
                    {price > 0 || ratesPerToken && previewMicro(tier.tokenPriceCredits) > 0 ? (
                      <Chip tone="ok">已配置</Chip>
                    ) : (
                      <Chip tone="stop">缺价</Chip>
                    )}
                  </td>
                  <td>
                    <button
                      className="media-remove-tier"
                      type="button"
                      disabled={busy || (hasTiers && indexes.length <= 1)}
                      title={hasTiers && indexes.length <= 1 ? "至少保留一个档位" : "移除该档位"}
                      onClick={() => onRemoveTier(index)}
                    >
                      移除
                    </button>
                  </td>
                </tr>
              );
            })}
          </tbody>
        </table>
      </div>

      {isVideo && tiers.some((tier) => tier.billingUnit === "request") ? (
        <div style={{ margin: "18px 0" }}>
          <h3>按次时长分档</h3>
          <p className="readout">
            按次模型可按时长分档定价；分档需连续覆盖镜头区间 {minDuration}–{maxDuration} 秒。未配置分档时整段沿用上方固定售价。
          </p>
          {indexes.map((index) => {
            const tier = drafts[index];
            if (!tier || tier.billingUnit !== "request") return null;
            const label = hasTiers ? (tier.resolutions[0] ?? `档位 ${index + 1}`) : "单张";
            const bands = tier.requestPriceTiers ?? [];
            const updateBands = (next: NonNullable<MediaModelDraft["requestPriceTiers"]>) =>
              onUpdateTier(index, { requestPriceTiers: next });
            return (
              <div key={`request-tiers-${index}`} style={{ marginBottom: 16 }}>
                <div className="form-row" style={{ justifyContent: "space-between", marginBottom: 8 }}>
                  <strong>{label} · {tier.id || "未设平台模型 ID"}</strong>
                  <button
                    className="btn btn-ghost btn-sm"
                    type="button"
                    disabled={busy}
                    onClick={() => {
                      const start = bands.length ? Number(bands[bands.length - 1].maxDuration || 0) + 1 : minDuration;
                      if (!Number.isInteger(start) || start > maxDuration) {
                        toastErr("分档已覆盖完整镜头区间，请先缩短现有分档再添加", "无法添加分档");
                        return;
                      }
                      updateBands([
                        ...bands,
                        {
                          minDuration: String(start),
                          maxDuration: String(maxDuration),
                          costCredits: tier.costCredits,
                          priceCredits: tier.priceCredits,
                        },
                      ]);
                    }}
                  >
                    添加分档
                  </button>
                </div>
                {bands.length === 0 ? (
                  <p className="readout">当前为固定售价 {tier.priceCredits || "未配置"} credit/req。</p>
                ) : (
                  <div className="table-scroll">
                    <table className="table" style={{ minWidth: 680, whiteSpace: "nowrap" }}>
                      <thead>
                        <tr>
                          <th>起始秒</th>
                          <th>结束秒</th>
                          <th className="num">成本 / req</th>
                          <th className="num">售价 / req</th>
                          <th aria-label="操作" />
                        </tr>
                      </thead>
                      <tbody>
                        {bands.map((band, row) => (
                          <tr key={`${index}-${row}`}>
                            <td>
                              <input
                                className="input num"
                                inputMode="numeric"
                                aria-label={`${name} ${label} 第 ${row + 1} 档起始秒`}
                                value={band.minDuration}
                                disabled={busy}
                                onChange={(event) => updateBands(bands.map((item, itemIndex) => itemIndex === row ? { ...item, minDuration: event.target.value } : item))}
                              />
                            </td>
                            <td>
                              <input
                                className="input num"
                                inputMode="numeric"
                                aria-label={`${name} ${label} 第 ${row + 1} 档结束秒`}
                                value={band.maxDuration}
                                disabled={busy}
                                onChange={(event) => updateBands(bands.map((item, itemIndex) => itemIndex === row ? { ...item, maxDuration: event.target.value } : item))}
                              />
                            </td>
                            <td className="num">
                              <input
                                className="media-price-input num"
                                inputMode="decimal"
                                aria-label={`${name} ${label} 第 ${row + 1} 档成本`}
                                value={band.costCredits}
                                disabled={busy}
                                onChange={(event) => updateBands(bands.map((item, itemIndex) => itemIndex === row ? { ...item, costCredits: event.target.value } : item))}
                              />
                            </td>
                            <td className="num">
                              <input
                                className="media-price-input num"
                                inputMode="decimal"
                                aria-label={`${name} ${label} 第 ${row + 1} 档售价`}
                                value={band.priceCredits}
                                disabled={busy}
                                onChange={(event) => updateBands(bands.map((item, itemIndex) => itemIndex === row ? { ...item, priceCredits: event.target.value } : item))}
                              />
                            </td>
                            <td>
                              <button
                                className="btn btn-ghost btn-sm"
                                type="button"
                                disabled={busy}
                                onClick={() => updateBands(bands.filter((_, itemIndex) => itemIndex !== row))}
                              >
                                移除
                              </button>
                            </td>
                          </tr>
                        ))}
                      </tbody>
                    </table>
                  </div>
                )}
              </div>
            );
          })}
        </div>
      ) : null}

      {!tokonFlash && !tokon26 && !tokonHappyWan ? <div style={{ margin: "18px 0" }}>
        <h3>路由池 · 每个档位独立配置</h3>
        <p className="readout">同一真实模型可绑定多个供应商，共用当前适配器、上游模型和能力。优先级小者先用，同优先级按权重轮转。</p>
        <p className="readout">媒体在生成阶段开始时选择供应商；任务受理后固定该供应商查询与结算，结果不明时进入核对，不跨供应商重复提交。</p>
        {indexes.map((index) => {
          const tier = drafts[index];
          const routes = tier.routes ?? [];
          const label = hasTiers ? (tier.resolutions[0] ?? "档位") : "单张";
          const routeLabel = `${name} ${label}`;
          const patchRoute = (row: number, patch: Partial<MediaRouteDraft>) => onUpdateTier(index, { routes: routes.map((route, i) => i === row ? { ...route, ...patch } : route) });
          return <div key={`routes-${index}`} style={{ marginBottom: 16 }}>
            <div className="form-row" style={{ justifyContent: "space-between", marginBottom: 8 }}>
              <strong>{label} · {tier.id || "未设平台模型 ID"}</strong>
              <button className="btn btn-ghost btn-sm" type="button" disabled={busy || routes.length >= 32} aria-label={`${routeLabel} 添加路由`} onClick={() => onUpdateTier(index, { routes: [...routes, { providerId: routes.length === 0 ? tier.providerId : "", priority: "100", weight: "1", enabled: true }] })}>添加供应商路由</button>
            </div>
            {routes.length === 0 ? <p className="readout">未配置路由池，使用卡片的单一供应商绑定。添加后由池内路由接管此档位。</p> : <>
              {!routes.some((route) => route.enabled) ? <Notice k="路由全部停用">此档位将拒绝新的生成请求，不会回退到单一供应商绑定。</Notice> : null}
              <div className="table-scroll"><table className="table" style={{ minWidth: 680, whiteSpace: "nowrap" }}><thead><tr><th>供应商</th><th>优先级 · 小者优先</th><th>权重 · 同级分流</th><th>启用</th><th>操作</th></tr></thead><tbody>
                {routes.map((route, row) => <tr key={row}>
                  <td><Select disabled={busy} ariaLabel={`${routeLabel} 路由 ${row + 1} 供应商`} value={route.providerId} onChange={(value) => patchRoute(row, { providerId: value })} options={[
                    { value: "", label: "选择供应商…" },
                    ...providerOptions.filter((option) => option.value && (option.value === route.providerId || !routes.some((existing) => existing.providerId === option.value))),
                  ]} /></td>
                  <td><input className="input num" style={{ width: 120 }} inputMode="numeric" disabled={busy} aria-label={`${routeLabel} 路由 ${row + 1} 优先级`} value={route.priority} onChange={(event) => patchRoute(row, { priority: event.target.value })} /></td>
                  <td><input className="input num" style={{ width: 100 }} inputMode="numeric" disabled={busy} aria-label={`${routeLabel} 路由 ${row + 1} 权重`} value={route.weight} onChange={(event) => patchRoute(row, { weight: event.target.value })} /></td>
                  <td><input type="checkbox" disabled={busy} aria-label={`${routeLabel} 路由 ${row + 1} 启用`} checked={route.enabled} onChange={(event) => patchRoute(row, { enabled: event.target.checked })} /></td>
                  <td><button className="btn btn-ghost btn-sm" type="button" disabled={busy} aria-label={`${routeLabel} 路由 ${row + 1} 移除`} onClick={() => onUpdateTier(index, { routes: routes.filter((_, i) => i !== row) })}>移除路由</button></td>
                </tr>)}
              </tbody></table></div>
              {routes.length === 1 ? <p className="readout">移除最后一条路由后恢复卡片的单一供应商绑定。修改后点击「保存配置」生效。</p> : null}
            </>}
          </div>;
        })}
      </div> : null}

      {hasTiers && unusedResolutions.length > 0 ? (
        <div className="media-add-tier">
          <span className="readout">添加档位</span>
          {unusedResolutions.map((resolution) => (
            <button
              key={resolution}
              className="media-add-chip"
              type="button"
              disabled={busy}
              title={`添加 ${resolution} 档位；不需要的档位可在行内移除`}
              onClick={() => onAddTier(indexes, resolution)}
            >
              + {resolution}
            </button>
          ))}
        </div>
      ) : null}

      {isVideo && legacyTiers.length ? (
        <Notice k="旧枚举时长">
          <div>
            {legacyTiers.map((tier) => (
              <div key={tier.id}>
                {tier.resolutions.join(" / ")}：{tier.legacyDurations!.join("、")} 秒
              </div>
            ))}
            <p>当前仅支持上述档位。转换后需点击「保存配置」才会生效。</p>
            <button
              className="btn btn-ghost btn-sm"
              type="button"
              disabled={busy}
              onClick={() =>
                onUpdateFamily(indexes, {
                  legacyDurations: undefined,
                  minDuration: lead.minDuration,
                  maxDuration: lead.maxDuration,
                })
              }
            >
              转换为连续区间 {lead.minDuration}–{lead.maxDuration} 秒
            </button>
          </div>
        </Notice>
      ) : null}

      {isVideo ? (
        <div className="media-trial">
          {legacyTiers.length ? (
            <Chip tone="hot">旧枚举时长试算</Chip>
          ) : (
            <div className="media-trial-config">
              <span className="media-trial-label">镜头时长</span>
              <input
                className="input num media-duration-input"
                inputMode="numeric"
                aria-label={`模型 ${name} 最小时长`}
                value={lead.minDuration}
                readOnly={Boolean(tokon26)}
                onChange={(event) =>
                  onUpdateFamily(indexes, { minDuration: event.target.value })
                }
              />
              <span className="media-range-dash">–</span>
              <input
                className="input num media-duration-input"
                inputMode="numeric"
                aria-label={`模型 ${name} 最大时长`}
                value={lead.maxDuration}
                readOnly={Boolean(tokon26)}
                onChange={(event) =>
                  onUpdateFamily(indexes, { maxDuration: event.target.value })
                }
              />
              <span className="media-trial-unit">秒</span>
            </div>
          )}
          <div className="media-trial-slider">
            {legacyDurations?.length ? (
              <Select
                ariaLabel={`模型 ${name} 试算时长`}
                value={String(duration)}
                onChange={(value) => setPreviewDuration(Number(value))}
                options={legacyDurations.map((value) => ({
                  value: String(value),
                  label: `${value} 秒`,
                }))}
              />
            ) : (
              <input
                className="media-duration-range"
                type="range"
                min={minDuration}
                max={maxDuration}
                step={1}
                aria-label={`模型 ${name} 试算时长`}
                value={duration}
                onChange={(event) => setPreviewDuration(Number(event.target.value))}
              />
            )}
            <span className="media-duration-value num">{duration}s</span>
          </div>
          <div className="media-trial-total">
            <span className="readout">
              {preview.resolutions[0] ?? "未设档位"} · {duration}s · {preview.billingUnit === "token"
                ? tokenSaleMicro > 0
                  ? `售价 ${preview.tokenPriceCredits} credit/1M token`
                  : "尚未配置 Token 售价"
                : preview.billingUnit === "request"
                  ? previewBand
                    ? `${previewBand.minDuration}–${previewBand.maxDuration}s 售价 ${previewBand.priceCredits} credit/req`
                    : preview.requestPriceTiers?.length
                      ? `当前时长未命中按次分档`
                      : preview.priceCredits ? `固定售价 ${preview.priceCredits} credit/req` : "尚未配置按次售价"
                  : preview.priceCredits ? `预算售价 ${preview.priceCredits} credit/秒` : "尚未配置售价"}
            </span>
            <span className="media-total-line">
              <span className="media-total-num num">{total}</span>
              <span className="media-total-unit">{preview.billingUnit === "request" ? "credit / request" : preview.billingUnit === "token" ? "" : "credit / 镜头"}</span>
            </span>
          </div>
        </div>
      ) : null}

      {!isVideo && hasTiers ? <div className="media-trial">
        <span className="readout">{preview.resolutions[0]} · {preview.priceCredits ? `售价 ${preview.priceCredits} credit/张` : "尚未配置售价"}</span>
      </div> : null}

      {isVideo && minimax && !minimax.videoReference ? <Notice k="视频参考不可用">
        MiniMax H3 Max Turbo 仅支持文生视频和首尾帧，不支持参考媒体。
        {reference ? <button className="btn btn-ghost btn-sm" type="button" disabled={busy} onClick={() => onUpdateFamily(indexes, { videoReference: undefined })}>移除不支持的视频参考配置</button> : null}
      </Notice> : isVideo ? (
        <div className="media-vr-panel">
          <label className="video-reference-toggle">
            <input
              type="checkbox"
              aria-label={`模型 ${name} 启用视频参考`}
              checked={reference !== null}
              disabled={busy}
              onChange={(event) =>
                onUpdateFamily(indexes, {
                  videoReference: event.target.checked
                    ? lead.videoReference ?? (tokonHappyWan ? tokonHappyWanReference() : {
                        enabled: true,
                        maxDurationSeconds: arkLongReference || isTokeneasy || magi ? "30" : "15",
                        maxImages: magi ? "10" : "8",
                        maxSegments: "1",
                        ...(magi || tokonFlash || tokon26 ? { maxAudioSeconds: "30" } : {}),
                        tokenCostCredits: isToapis || tokonFlash ? "0" : "",
                        tokenPriceCredits: isToapis || tokonFlash ? "0" : "",
                      })
                    : undefined,
                })
              }
            />
            <span>
              <strong>启用视频参考</strong>
              <span className="video-reference-note">
                {" "}整卡共享 · {tokonHappyWan ? "参考视频和成片分别按实际秒数结算" : <>原片段 + 替换图 · {referenceSecondPrice
                  ? "参考视频与普通视频使用同档每输出秒价格"
                  : isToapis
                  ? preview.billingUnit === "request"
                    ? "按每次请求固定价格结算"
                    : preview.billingUnit === "token"
                      ? "按实际 total_tokens 幂等结算"
                      : "按输出秒数和档位售价结算"
                  : "按实际 usage token 幂等实扣，不按秒预估"}</>}
              </span>
            </span>
          </label>
          {reference ? (
            <>
              <div className="video-reference-grid">
                <label className="field">
                  <span className="field-label">片段上限（秒）</span>
                  <input
                    className="input num"
                    type="number"
                    inputMode="numeric"
                    min={2}
                    max={tokonHappyWan ? TOKON_HAPPYWAN_MAX_DURATION : isToapis ? (kling || magi ? 30 : 15) : arkLongReference || isTokeneasy ? 30 : 90}
                    step={1}
                    aria-label={`模型 ${name} 视频参考时长上限`}
                    value={reference.maxDurationSeconds}
                    disabled={busy}
                    onChange={(event) =>
                      onUpdateFamily(indexes, {
                        videoReference: {
                          ...reference,
                          maxDurationSeconds: event.target.value,
                        },
                      })
                    }
                  />
                </label>
                <label className="field">
                  <span className="field-label">替换图上限</span>
                  <input
                    className="input num"
                    type="number"
                    inputMode="numeric"
                    min={1}
                    max={tokonHappyWan ? 50 : kling || wan || magi ? 10 : 8}
                    step={1}
                    aria-label={`模型 ${name} 视频参考图上限`}
                    value={reference.maxImages}
                    disabled={busy}
                    onChange={(event) =>
                      onUpdateFamily(indexes, {
                        videoReference: { ...reference, maxImages: event.target.value },
                      })
                    }
                  />
                </label>
                <label className="field">
                  <span className="field-label">执行段上限</span>
                  <input
                    className="input num"
                    type="number"
                    inputMode="numeric"
                    min={1}
                    max={30}
                    step={1}
                    aria-label={`模型 ${name} 视频参考执行段上限`}
                    value={reference.maxSegments ?? "1"}
                    disabled={busy}
                    onChange={(event) =>
                      onUpdateFamily(indexes, {
                        videoReference: { ...reference, maxSegments: event.target.value },
                      })
                    }
                  />
                  <span className="video-reference-note">1 = 仅整段；多段只在事实镜头边界自动拆分</span>
                </label>
                {!isTokeneasy && (!isToapis || wan || magi) ? <label className="field">
                  <span className="field-label">参考音频上限（秒）</span>
                  <input
                    className="input num"
                    type="number"
                    inputMode="numeric"
                    min={0}
                    max={Number(reference.maxDurationSeconds) || (tokonHappyWan ? TOKON_HAPPYWAN_MAX_DURATION : 90)}
                    step={1}
                    aria-label={`模型 ${name} 参考音频时长上限`}
                    value={reference.maxAudioSeconds ?? "0"}
                    disabled={busy}
                    onChange={(event) =>
                      onUpdateFamily(indexes, {
                        videoReference: { ...reference, maxAudioSeconds: event.target.value },
                      })
                    }
                  />
                  <span className="video-reference-note">0 = 不发送原片音轨。{tokonHappyWan ? "参考音频合计上限 45 秒" : wan ? "Wan 3.0 参考音频合计上限 15 秒" : magi ? "MAGI-2 参考音频合计上限 30 秒" : tokon26 ? "参考视频和参考音频各合计最多 30 秒" : tokonFlash || arkSeedance25 ? "参考音频单段上限 30 秒" : "Ark 2.0 单段上限 15 秒"}</span>
                </label> : null}
                {!isToapis && !referenceSecondPrice ? <label className="field">
                  <span className="field-label">Token 成本（Credit/1M token）</span>
                  <input className="input num" inputMode="decimal" aria-label={`模型 ${name} 视频参考 token 成本`} value={reference.tokenCostCredits} disabled={busy} onChange={(event) => onUpdateTier(previewIndex, { videoReference: { ...reference, tokenCostCredits: event.target.value } })} />
                </label> : null}
                {!isToapis && !referenceSecondPrice ? <label className="field">
                  <span className="field-label">Token 售价（Credit/1M token）</span>
                  <input className="input num" inputMode="decimal" aria-label={`模型 ${name} 视频参考 token 售价`} value={reference.tokenPriceCredits} disabled={busy} onChange={(event) => onUpdateTier(previewIndex, { videoReference: { ...reference, tokenPriceCredits: event.target.value } })} />
                </label> : null}
              </div>
              {isToapis || tokonHappyWan ? (
                <div role="group" aria-label={`模型 ${name} 视频参考价格`}>
                  <p className="video-reference-note">
                    {tokonHappyWan
                      ? "下表设置输入视频每秒成本和售价，输出每秒费率在上方设置。"
                      : magi
                      ? "MAGI-2 参考图片、视频和音频不单独计费，沿用输出秒数计价。"
                      : preview.billingUnit === "request"
                      ? "无论镜头时长或是否输入视频，均按每次请求的固定价格结算。"
                      : preview.billingUnit === "token"
                        ? "输入视频的实际用量按本档输入视频 Token 费率结算；上方按秒价格仅作预算参考。"
                        : "视频参考按输出秒数计费，与上方档位共用成本价和售价。"}
                  </p>
                  {!magi ? <div className="table-scroll">
                    <table className="table media-tier-table">
                      <thead>
                        <tr>
                          <th>档位</th>
                          <th className="num">{preview.billingUnit === "request" ? "成本价（credit/req）" : preview.billingUnit === "token" ? "成本价（credit/1M token）" : "成本价（credit/秒）"}</th>
                          <th className="num">{preview.billingUnit === "request" ? "售价（credit/req）" : preview.billingUnit === "token" ? "输入视频参考价（credit/1M token）" : "售价（credit/秒）"}</th>
                          <th>状态</th>
                        </tr>
                      </thead>
                      <tbody>
                        {indexes.map((index) => {
                          const tier = drafts[index];
                          const label = tierLabel(tier);
                          const tokenReference = tier.billingUnit === "token";
                          const independentReferencePricing = hasIndependentReferencePrice(tier);
                          const referenceCostValue = tokenReference
                            ? tier.videoReference?.tokenCostCredits ?? "0"
                            : independentReferencePricing
                              ? tier.videoReference?.costCredits ?? tier.costCredits
                              : tier.costCredits;
                          const referencePriceValue = tokenReference
                            ? tier.videoReference?.tokenPriceCredits ?? "0"
                            : independentReferencePricing
                              ? tier.videoReference?.priceCredits ?? tier.priceCredits
                              : tier.priceCredits;
                          return (
                            <tr key={`${familyId}-reference-${index}`}>
                              <td>{label}</td>
                              <td className="num">
                                <input
                                  className="media-price-input num"
                                  inputMode="decimal"
                                  aria-label={`模型 ${name} 视频参考 ${label} 成本价`}
                                  value={referenceCostValue}
                                  disabled={busy}
                                  onChange={(event) => onUpdateTier(index, tokenReference
                                    ? { videoReference: { ...tier.videoReference!, tokenCostCredits: event.target.value } }
                                    : independentReferencePricing
                                      ? { videoReference: { ...tier.videoReference!, costCredits: event.target.value } }
                                      : { costCredits: event.target.value })}
                                />
                              </td>
                              <td className="num">
                                <input
                                  className="media-price-input num"
                                  inputMode="decimal"
                                  aria-label={`模型 ${name} 视频参考 ${label} ${tier.billingUnit === "token" ? "预算参考价" : "售价"}`}
                                  placeholder="待配置"
                                  value={referencePriceValue}
                                  disabled={busy}
                                  onChange={(event) => onUpdateTier(index, tokenReference
                                    ? { videoReference: { ...tier.videoReference!, tokenPriceCredits: event.target.value } }
                                    : independentReferencePricing
                                      ? { videoReference: { ...tier.videoReference!, priceCredits: event.target.value } }
                                      : { priceCredits: event.target.value })}
                                />
                              </td>
                              <td>
                                {previewMicro(referencePriceValue) > 0
                                  ? <Chip tone="ok">已配置</Chip>
                                  : <Chip tone="stop">缺价</Chip>}
                              </td>
                            </tr>
                          );
                        })}
                      </tbody>
                    </table>
                  </div> : null}
                </div>
              ) : referenceSecondPrice ? (
                <div className="media-vr-summary">
                  <span>{tierLabel(preview)} · 成本 <b>{preview.costCredits || "0"}</b> / 售价 <b>{preview.priceCredits || "0"}</b> credit/秒</span>
                </div>
              ) : (
                <div className="media-vr-summary">
                  <span>
                    Token 毛利 <b className="media-margin">{referenceMargin}</b>
                  </span>
                  <span>
                    旧按秒口径（跟随档位，只读）：成本 <b>{preview.costCredits || "0"}</b> / 售价{" "}
                    <b>{preview.priceCredits || "0"}</b>
                  </span>
                </div>
              )}
            </>
          ) : null}
        </div>
      ) : null}
      </div>
    </article>
  );
});
