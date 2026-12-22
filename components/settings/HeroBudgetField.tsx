"use client";

import { useT } from "@/components/LocaleProvider";
import { HERO_BUDGET_PRESETS, budgetPresetOf, type HeroBudgetCeiling, type HeroBudgetPreset } from "./hero-model";

/**
 * The six delegation budget numbers with a three-preset convenience switch.
 * The preset label is derived, never stored: picking a preset writes its six
 * numbers into the document, and editing any number flips the display to
 * "custom". The Worker enforces the numbers, not the label — presets are an
 * authoring convenience, not a policy promise.
 */
const BUDGET_FIELDS: { key: keyof HeroBudgetCeiling; labelKey: string; min: number; step: number }[] = [
  { key: "maxModelCalls", labelKey: "settings.heroes.budget.maxModelCalls", min: 1, step: 1 },
  { key: "maxToolCalls", labelKey: "settings.heroes.budget.maxToolCalls", min: 0, step: 1 },
  { key: "maxTotalTokens", labelKey: "settings.heroes.budget.maxTotalTokens", min: 1, step: 1000 },
  { key: "maxOutputTokens", labelKey: "settings.heroes.budget.maxOutputTokens", min: 1, step: 500 },
  { key: "maxCostUsdMicros", labelKey: "settings.heroes.budget.maxCostUsdMicros", min: 0, step: 10000 },
  { key: "maxWallTimeMs", labelKey: "settings.heroes.budget.maxWallTimeMs", min: 1000, step: 10000 },
];

const PRESET_ORDER: HeroBudgetPreset[] = ["small", "standard", "large", "custom"];

export function HeroBudgetField({ budget, onChange }: {
  budget: HeroBudgetCeiling;
  onChange: (budget: HeroBudgetCeiling) => void;
}) {
  const t = useT();
  const active = budgetPresetOf(budget);
  const pickPreset = (preset: HeroBudgetPreset) => {
    if (preset === "custom") return; // custom is a display state, not a write
    onChange({ ...HERO_BUDGET_PRESETS[preset] });
  };
  const setField = (key: keyof HeroBudgetCeiling, raw: string) => {
    const value = Number(raw);
    if (!Number.isFinite(value)) return;
    onChange({ ...budget, [key]: value });
  };
  return (
    <div className="global-hero-budget wide">
      <div className="heroes-filter is-quarters" role="group" aria-label={t("settings.heroes.budget.presetsAria")}>
        {PRESET_ORDER.map((preset) => (
          <button key={preset} type="button" aria-pressed={active === preset}
            disabled={preset === "custom"} onClick={() => pickPreset(preset)}>
            {t(`settings.heroes.budget.preset.${preset}`)}
          </button>
        ))}
      </div>
      <div className="global-hero-budget-grid">
        {BUDGET_FIELDS.map(({ key, labelKey, min, step }) => (
          <label key={key} className="global-hero-budget-field">
            <span>{t(labelKey)}</span>
            <input type="number" min={min} step={step} value={budget[key]}
              onChange={(event) => setField(key, event.target.value)} />
          </label>
        ))}
      </div>
      <p className="global-hero-hint">{t("settings.heroes.budget.hint")}</p>
    </div>
  );
}