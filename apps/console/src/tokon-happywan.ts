export const TOKON_HAPPYWAN_BASE_URL = "https://tokon.tech/v1";
export const TOKON_HAPPYWAN_RESOLUTIONS = ["480p", "720p", "1080p"] as const;
export const TOKON_HAPPYWAN_MAX_DURATION = 45;

export const TOKON_HAPPYWAN_GROUPS = [
  { key: "7", label: "七折", providerName: "Tokon HappyWan七折", minDuration: 4, audioToggle: false, returnLastFrame: false },
  { key: "8", label: "八折", providerName: "Tokon HappyWan八折", minDuration: 2, audioToggle: true, returnLastFrame: true },
] as const;

const STANDARD_PRICES = ["0.30", "0.60", "1.20"];
const STANDARD_SEVEN_COSTS = ["0.21", "0.42", "0.84"];
const STANDARD_EIGHT_COSTS = ["0.24", "0.48", "0.96"];

const MODELS = [
  {
    upstreamModel: "happywan",
    name: "Tokon HappyWan",
    outputPrices: STANDARD_PRICES,
    inputPrices: STANDARD_PRICES,
    costs: {
      "7": { output: STANDARD_SEVEN_COSTS, input: STANDARD_SEVEN_COSTS },
      "8": { output: STANDARD_EIGHT_COSTS, input: STANDARD_EIGHT_COSTS },
    },
  },
  {
    upstreamModel: "happywan-prime",
    name: "Tokon HappyWan Prime",
    outputPrices: ["0.45", "0.90", "1.80"],
    inputPrices: ["0.27", "0.54", "1.08"],
    costs: {
      "7": { output: ["0.315", "0.63", "1.26"], input: ["0.189", "0.378", "0.756"] },
      "8": { output: ["0.36", "0.72", "1.44"], input: ["0.216", "0.432", "0.864"] },
    },
  },
] as const;

export const TOKON_HAPPYWAN_PRESETS = MODELS.flatMap((model) => TOKON_HAPPYWAN_GROUPS.map((group) => ({
  ...group,
  name: `${model.name} ${group.label}`,
  upstreamModel: model.upstreamModel,
  tiers: TOKON_HAPPYWAN_RESOLUTIONS.map((resolution, index) => ({
    id: `tokon-${model.upstreamModel}-${group.key}-${resolution}`,
    resolution,
    costCredits: model.costs[group.key].output[index],
    priceCredits: model.outputPrices[index],
    inputCostCredits: model.costs[group.key].input[index],
    inputPriceCredits: model.inputPrices[index],
  })),
})));

export function isTokonHappyWan(upstreamModel: string): boolean {
  return MODELS.some((model) => model.upstreamModel === upstreamModel.trim());
}

export function tokonHappyWanPreset(id: string) {
  return TOKON_HAPPYWAN_PRESETS.find((preset) => preset.tiers.some((tier) => tier.id === id.trim()));
}
