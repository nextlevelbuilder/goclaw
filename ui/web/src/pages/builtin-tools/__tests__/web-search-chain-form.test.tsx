import { expect, it } from "vitest";
import { parseInitialEntries } from "../web-search-chain-form";

it("adds Context.dev to existing provider chains without changing their priority", () => {
  const entries = parseInitialEntries({ provider_order: ["serply", "exa"] });
  expect(entries.slice(0, 2).map((entry) => entry.name)).toEqual(["serply", "exa"]);
  expect(entries[entries.length - 1]?.name).toBe("contextdev");
});

it("keeps Context.dev overrides without loading credentials into the form", () => {
  const entries = parseInitialEntries({
    provider_order: ["contextdev", "exa"],
    contextdev: { enabled: false, max_results: 3, api_key: "fixture-token" },
  });
  expect(entries.filter((entry) => entry.name === "contextdev")).toHaveLength(1);
  expect(entries[0]).toMatchObject({ name: "contextdev", enabled: false, max_results: 3 });
  expect(entries[0]).not.toHaveProperty("apiKey");
});
