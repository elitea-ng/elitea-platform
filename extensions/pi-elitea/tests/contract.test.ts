/**
 * Every route the artifact and skill code calls is in services/elitea-main/api/openapi/v2.yaml
 * with the `client` tag and at the path the code builds. A route that loses the tag, or moves, fails
 * here and not on a person's machine. (The fakes in tests/support follow the handlers, not this file;
 * this file only pins the names.)
 */
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { test } from "node:test";

const SPEC = readFileSync(join(import.meta.dirname, "..", "..", "..", "services", "elitea-main", "api", "openapi", "v2.yaml"), "utf8").split("\n");

/** operationId -> [method, path template as the spec writes it] */
const CALLS: Record<string, [string, string]> = {
  createTransferGrant: ["post", "/artifacts/grants/{projectID}/{bucket}"],
  commitTransferGrant: ["post", "/artifacts/grants/{projectID}/{grantID}:commit"],
  presignUploadPart: ["post", "/artifacts/grants/{projectID}/{grantID}/parts/{partNumber}"],
  completeMultipartUpload: ["post", "/artifacts/grants/{projectID}/{grantID}:completeMultipart"],
  abortMultipartUpload: ["post", "/artifacts/grants/{projectID}/{grantID}:abortMultipart"],
  downloadObject: ["get", "/artifacts/objects/{projectID}/{bucket}/{key}"],
  listSkills: ["get", "/elitea_core/skills/prompt_lib/{project_id}"],
  getSkillTrust: ["get", "/elitea_core/skill_trust/prompt_lib/{project_id}/{skill_id}"],
  exportSkill: ["get", "/elitea_core/skill_export/prompt_lib/{project_id}/{skill_id}"],
  listSkillFiles: ["get", "/elitea_core/skill_files/prompt_lib/{project_id}/{skill_id}/{version_id}"],
  getSkillFile: ["get", "/elitea_core/skill_file/prompt_lib/{project_id}/{skill_id}/{version_id}/{path}"],
  importSkill: ["post", "/elitea_core/skill_import/prompt_lib/{project_id}"],
  validateSkillForPublish: ["post", "/elitea_core/publish_skill_validate/prompt_lib/{project_id}/{skill_id}/{version_id}"],
  publishSkill: ["post", "/elitea_core/publish_skill/prompt_lib/{project_id}/{skill_id}/{version_id}"],
};

function operation(id: string): { path: string; method: string; tags: string } {
  const at = SPEC.findIndex((line) => line.trim() === `operationId: ${id}`);
  assert.ok(at > 0, `${id} is not in v2.yaml`);
  let method = "";
  let path = "";
  for (let i = at; i >= 0 && !path; i--) {
    const line = SPEC[i] as string;
    if (!method && /^    (get|post|put|delete|head):$/.test(line)) method = line.trim().slice(0, -1);
    if (/^  \/\S+:$/.test(line)) path = line.trim().slice(0, -1);
  }
  const tags = SPEC.slice(at, at + 40).find((line) => /^\s+tags:/.test(line)) ?? "";
  return { path, method, tags };
}

test("contract: each route the extension calls is client-tagged and at the path the code builds", () => {
  for (const [id, [method, path]] of Object.entries(CALLS)) {
    const found = operation(id);
    assert.equal(found.path, path, id);
    assert.equal(found.method, method, id);
    assert.match(found.tags, /\bclient\b/, `${id} has lost the client tag`);
  }
});

test("contract: the grant request names a PUT, which the contract says is the only method", () => {
  const at = SPEC.findIndex((line) => line.trim() === "CreateTransferGrantRequest:");
  const block = SPEC.slice(at, at + 12).join("\n");
  assert.match(block, /required: \[method, content_type, max_bytes\]/);
  assert.match(block, /enum: \[PUT\]/);
});
