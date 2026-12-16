import { describe, expect, it } from "vitest";

import { isCatalogModel, modelOptionsForKind } from "./modelCatalog";

describe("modelCatalog", () => {
  it("offers the models the runtime badge already names", () => {
    const claude = modelOptionsForKind("claude-code").map((o) => o.value);
    expect(claude.slice(1, 4)).toEqual([
      "claude-opus-5-5",
      "claude-sonnet-5-5",
      "claude-fable-5-1",
    ]);
    expect(modelOptionsForKind("codex").map((o) => o.value)[1]).toBe(
      "gpt-6-astra",
    );
    expect(isCatalogModel("claude-code", "claude-opus-5-5")).toBe(true);
    expect(isCatalogModel("opencode", "gpt-6-astra")).toBe(true);
    expect(isCatalogModel("claude-code", "claude-sonnet-4-6")).toBe(true);
  });
});
