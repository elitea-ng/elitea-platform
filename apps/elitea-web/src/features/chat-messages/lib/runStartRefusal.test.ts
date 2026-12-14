import { describe, expect, it } from "vitest";

import { codedStartRefusalText } from "./runStartRefusal";

describe("codedStartRefusalText", () => {
  it("names the per-message skill limit (#3711)", () => {
    expect(codedStartRefusalText("project_skills_limit")).toBe(
      "A message can use at most five skills. Remove a ~skill mention or a picked skill, then send.",
    );
  });

  it("names an addressee that left the conversation", () => {
    expect(codedStartRefusalText("addressee_not_in_conversation")).toMatch(/no longer in this conversation/);
  });

  it("has nothing for other codes or non-strings", () => {
    expect(codedStartRefusalText("project_skills_too_large")).toBeUndefined();
    expect(codedStartRefusalText("toString")).toBeUndefined();
    expect(codedStartRefusalText(undefined)).toBeUndefined();
  });
});
