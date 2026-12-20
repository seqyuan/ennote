import { describe, expect, it } from "vitest";
import { HERO_AVATAR_COLORS, avatarColor } from "@/components/settings/HeroAvatar";

// A Hero's colour is a free string in its document: a file written by hand or
// by an older version can carry a name this build does not style. Falling back
// to neutral keeps the avatar drawn instead of emitting a class that matches no
// rule.
describe("avatarColor", () => {
  it("keeps a colour the theme defines", () => {
    expect(avatarColor("accent")).toBe("accent");
  });

  it("falls back to neutral for a name it does not know", () => {
    expect(avatarColor("#ff0000")).toBe("neutral");
    expect(avatarColor("")).toBe("neutral");
  });

  it("offers only theme tokens, so a Hero colour follows light and dark", () => {
    expect([...HERO_AVATAR_COLORS]).toEqual(["neutral", "accent", "info", "success", "warning", "danger"]);
  });
});
