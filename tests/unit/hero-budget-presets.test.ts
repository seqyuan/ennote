import { describe, expect, it } from "vitest";
import { HERO_BUDGET_PRESETS, budgetPresetOf, defaultHero, type HeroBudgetCeiling } from "@/components/settings/hero-model";

describe("hero budget presets", () => {
  it("derives the preset from the six numbers", () => {
    expect(budgetPresetOf({ ...HERO_BUDGET_PRESETS.small })).toBe("small");
    expect(budgetPresetOf({ ...HERO_BUDGET_PRESETS.standard })).toBe("standard");
    expect(budgetPresetOf({ ...HERO_BUDGET_PRESETS.large })).toBe("large");
  });

  it("any single differing field flips the display to custom", () => {
    for (const preset of ["small", "standard", "large"] as const) {
      const base = HERO_BUDGET_PRESETS[preset];
      for (const field of Object.keys(base) as (keyof HeroBudgetCeiling)[]) {
        const modified = { ...base, [field]: base[field] + 1 };
        expect(budgetPresetOf(modified), `${preset}.${field}`).toBe("custom");
      }
    }
  });

  it("defaultHero equals the standard preset (behavior unchanged)", () => {
    const hero = defaultHero("reviewer", "Reviewer", "provider/model");
    expect(hero.delegation.budgetCeiling).toEqual(HERO_BUDGET_PRESETS.standard);
    expect(budgetPresetOf(hero.delegation.budgetCeiling)).toBe("standard");
  });
});