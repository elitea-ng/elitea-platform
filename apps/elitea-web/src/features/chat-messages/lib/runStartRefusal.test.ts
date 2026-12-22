import { describe, expect, it } from "vitest";

import { codedStartRefusalText } from "./runStartRefusal";

describe("codedStartRefusalText", () => {
  it("keeps the server's count for the per-message skill limit (#3711)", () => {
    expect(codedStartRefusalText("project_skills_limit", "This message uses 8 skills. A message can use at most 5.")).toBe(
      "This message uses 8 skills. A message can use at most 5.",
    );
  });

  it("names the per-message skill limit when the server sends no message (#3711)", () => {
    expect(codedStartRefusalText("project_skills_limit")).toBe(
      "A message can use at most five skills. Remove a ~skill mention, a picked skill or a pinned skill, then send.",
    );
  });

  it("names an addressee that left the conversation", () => {
    expect(codedStartRefusalText("addressee_not_in_conversation", "server words")).toMatch(/no longer in this conversation/);
  });

  it("has nothing for other codes or non-strings", () => {
    expect(codedStartRefusalText("project_skills_too_large")).toBeUndefined();
    expect(codedStartRefusalText("toString")).toBeUndefined();
    expect(codedStartRefusalText(undefined)).toBeUndefined();
  });
});
