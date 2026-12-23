import { describe, expect, it } from "vitest";

import { codedStartRefusalText, startRefusalRemedy } from "./runStartRefusal";

describe("codedStartRefusalText", () => {
  it("keeps the server's count for the per-message skill limit (#3711)", () => {
    expect(codedStartRefusalText("project_skills_limit", "This message names 8 skills. A message can name at most 5.")).toBe(
      "This message names 8 skills. A message can name at most 5.",
    );
  });

  it("names the per-message skill limit when the server sends no message (#3711)", () => {
    expect(codedStartRefusalText("project_skills_limit")).toBe(
      "A message can name at most five skills, without the skills pinned to the conversation. Remove a ~skill mention or a picked skill, then send.",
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

describe("startRefusalRemedy", () => {
  it("gives the message back for the skill refusals only (#4090)", () => {
    for (const error of ["project_skills_limit", "project_skills_too_large", "project_skill_name_conflict", "project_skill_unknown"]) {
      expect(startRefusalRemedy({ error })).toEqual({ editMessage: true });
    }
    for (const body of [{ error: "unsupported_agent_execution" }, { error: 5 }, "project_skills_limit", null, undefined]) {
      expect(startRefusalRemedy(body)).toEqual({});
    }
  });
});
