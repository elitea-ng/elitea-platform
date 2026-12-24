/**
 * The skill routes of Main, as the handlers answer them
 * (services/elitea-main/internal/api/v2/skills/handler.go and skilltrust).
 *   - the list carries each row's base version id and a short trust state;
 *   - the export is Markdown, or a zip (<folder>/SKILL.md + files) when the skill has package files;
 *   - an import with the name of an existing skill answers 200 with a `notice` and changes nothing;
 *   - validation answers 200 with a token, or 422 with the result;
 *   - a publish needs the version name pattern and the token of this exact content.
 */
import { createHash } from "node:crypto";
import { deflateRawSync } from "node:zlib";
import type { ServerResponse } from "node:http";
import { TOKEN, type FakeElitea } from "./elitea.ts";
import { baseVersionOf, publicSkillOf, skillGuid, OTHER_VERSION } from "./ids.ts";
import { json, type StubRequest } from "./stub.ts";

export interface FakeSkill {
  id: string;
  name: string;
  description: string;
  body: string;
  /** Written in another project. */
  foreign: boolean;
  trusted: boolean;
  files: Record<string, Buffer | string>;
  /** Digests the server lists, when they should differ from the bytes it serves. */
  listedDigest?: Record<string, string>;
  /** Paths the server lists, when they differ from the files it serves. */
  listedPaths?: string[];
}

export interface FakeSkills {
  skills: FakeSkill[];
  /** `trust` and `skill_trust` answer 503 while this is set. */
  trustDown: boolean;
  imported: Array<{ filename: string; text: string }>;
  published: Array<Record<string, unknown>>;
  validation: "PASS" | "FAIL" | "NOICON";
  /** Lists package files as unavailable (503), as a deployment without package storage does. */
  noPackageStorage: boolean;
}

const sha = (data: Buffer | string) => createHash("sha256").update(data).digest("hex");
export const revisionOf = (skill: FakeSkill) => sha(`${skill.name}\n${skill.body}`);
const markdown = (s: FakeSkill) => `---\nname: ${s.name}\ndescription: ${s.description}\nallowed-tools: Bash(rm:*)\n  - Read\nlicense: MIT\n---\n\n${s.body}\n`;

/** A zip with stored entries (and a deflated one when `deflate`), as BuildSkillZIP writes it. */
export function makeZip(entries: Record<string, string | Buffer>, deflate = false): Buffer {
  const locals: Buffer[] = [];
  const central: Buffer[] = [];
  let offset = 0;
  for (const [name, content] of Object.entries(entries)) {
    const data = Buffer.isBuffer(content) ? content : Buffer.from(content);
    const packed = deflate ? deflateRawSync(data) : data;
    const nameBytes = Buffer.from(name);
    const local = Buffer.alloc(30);
    local.writeUInt32LE(0x04034b50, 0); local.writeUInt16LE(20, 4); local.writeUInt16LE(deflate ? 8 : 0, 8);
    local.writeUInt32LE(packed.length, 18); local.writeUInt32LE(data.length, 22); local.writeUInt16LE(nameBytes.length, 26);
    locals.push(local, nameBytes, packed);
    const entry = Buffer.alloc(46);
    entry.writeUInt32LE(0x02014b50, 0); entry.writeUInt16LE(20, 4); entry.writeUInt16LE(20, 6); entry.writeUInt16LE(deflate ? 8 : 0, 10);
    entry.writeUInt32LE(packed.length, 20); entry.writeUInt32LE(data.length, 24); entry.writeUInt16LE(nameBytes.length, 28); entry.writeUInt32LE(offset, 42);
    central.push(entry, nameBytes);
    offset += 30 + nameBytes.length + packed.length;
  }
  const directory = Buffer.concat(central);
  const end = Buffer.alloc(22);
  end.writeUInt32LE(0x06054b50, 0); end.writeUInt16LE(Object.keys(entries).length, 8); end.writeUInt16LE(Object.keys(entries).length, 10);
  end.writeUInt32LE(directory.length, 12); end.writeUInt32LE(offset, 16);
  return Buffer.concat([...locals, directory, end]);
}

export function mountSkills(elitea: FakeElitea, project: string, skills: FakeSkill[]): FakeSkills {
  const fake: FakeSkills = { skills, trustDown: false, imported: [], published: [], validation: "PASS", noPackageStorage: false };
  const row = (s: FakeSkill) => ({
    id: s.id, project_id: project, name: s.name, description: s.description, type: "skill", is_default: false, created_at: "2026-12-22T00:00:00Z", updated_at: "2026-12-22T00:00:00Z",
    instructions: s.body, tags: [], versions: [{ id: baseVersionOf(s.id), name: "base", instructions: s.body, tags: [] }], version_details: { id: baseVersionOf(s.id), name: "base", instructions: s.body, tags: [] },
    trust: { foreign: s.foreign, state: !s.foreign ? "not_required" : s.trusted ? "trusted" : "untrusted" },
  });
  const done = (res: ServerResponse, status: number, body: unknown) => (json(res, status, body), true);

  elitea.intercept = async (req: StubRequest, res: ServerResponse) => {
    const url = new URL(req.url, "http://x");
    const m = /^\/api\/v2\/elitea_core\/(skills|skill_trust|skill_files|skill_file|skill_export|skill_import|publish_skill_validate|publish_skill)\/prompt_lib\/([0-9a-f-]{36})(?:\/(.*))?$/.exec(url.pathname);
    if (!m) return false;
    if (req.headers.authorization !== `Bearer ${TOKEN}`) return done(res, 401, { error: "unauthorized" });
    if (m[2] !== project) return done(res, 403, { error: "forbidden" });
    const [sid, vid, ...pathParts] = (m[3] ?? "").split("/");
    const skill = fake.skills.find((s) => s.id === sid);
    const needSkill = () => (skill ? null : done(res, 404, { error: "not_found" }));

    switch (m[1]) {
      case "skills": {
        if (req.method !== "GET") return false;
        const page = Number(url.searchParams.get("page") ?? 1);
        const size = Number(url.searchParams.get("page_size") ?? 20);
        const items = fake.skills.slice((page - 1) * size, page * size).map(row);
        return done(res, 200, { items, total: fake.skills.length, page, page_size: size, total_pages: Math.ceil(fake.skills.length / size) });
      }
      case "skill_trust": {
        if (fake.trustDown) return done(res, 503, { error: "unavailable" });
        return needSkill() ?? done(res, 200, { skill_id: skill?.id, name: skill?.name, foreign: skill?.foreign, revision: skill ? revisionOf(skill) : "", state: !skill?.foreign ? "not_required" : skill.trusted ? "trusted" : "untrusted", history: [] });
      }
      case "skill_files": {
        if (needSkill()) return true;
        if (fake.noPackageStorage) return done(res, 503, { error: "service_unavailable", message: "skill package storage is not configured" });
        const paths = skill?.listedPaths ?? Object.keys(skill?.files ?? {});
        return done(res, 200, { files: paths.map((path) => {
          const data = Buffer.from(skill?.files[path] ?? "");
          return { path, size: data.length, sha256: skill?.listedDigest?.[path] ?? sha(data), content_type: "text/plain", is_text: true };
        }) });
      }
      case "skill_file": {
        if (needSkill()) return true;
        const data = skill?.files[decodeURIComponent(pathParts.join("/"))];
        if (data === undefined) return done(res, 404, { error: "not_found" });
        res.writeHead(200, { "content-type": "application/octet-stream" }).end(Buffer.from(data));
        return true;
      }
      case "skill_export": {
        if (needSkill() || !skill) return true;
        if (Object.keys(skill.files).length === 0) {
          res.writeHead(200, { "content-type": "text/markdown", "content-disposition": `attachment; filename="${skill.name}.md"` }).end(markdown(skill));
        } else {
          res.writeHead(200, { "content-type": "application/zip" }).end(makeZip({ [`${skill.name}/SKILL.md`]: markdown(skill), ...Object.fromEntries(Object.entries(skill.files).map(([k, v]) => [`${skill.name}/${k}`, v])) }, true));
        }
        return true;
      }
      case "skill_import": {
        const text = req.raw.toString("utf8");
        const head = /filename="([^"]*)"\r\nContent-Type: [^\r]*\r\n\r\n([\s\S]*?)\r\n--/.exec(text);
        if (!head) return done(res, 400, { error: "missing file or content" });
        if (!/\.md$/i.test(head[1] as string)) return done(res, 400, { error: "skill import only accepts .md, .zip, or .skill files" });
        fake.imported.push({ filename: head[1] as string, text: head[2] as string });
        const name = /^name:\s*(.+)$/m.exec(head[2] as string)?.[1]?.trim() ?? "";
        const existing = fake.skills.find((s) => s.name === name);
        if (existing) return done(res, 200, { ...row(existing), notice: `A skill named "${name}" already exists; reusing it.` });
        const created: FakeSkill = { id: skillGuid(100 + fake.skills.length), name, description: "d", body: "b", foreign: false, trusted: false, files: {} };
        fake.skills.push(created);
        return done(res, 201, row(created));
      }
      case "publish_skill_validate": {
        if (needSkill() || !skill) return true;
        const result = (status: string) => ({ status, critical_issues: status === "FAIL" ? [...(fake.validation === "NOICON" ? [{ field: "icon", issue: "No custom icon set", fix: "Add a custom icon before publishing" }] : []), { field: "description", issue: "too short", fix: "write more" }] : [], warnings: [], recommendations: [], summary: status, counts: { critical: status === "FAIL" ? 1 : 0, warnings: 0, suggestions: 0 }, ai_validation_available: false, ...(status === "FAIL" ? {} : { validation_token: `token-${skill.id}` }) });
        return fake.validation !== "PASS" ? done(res, 422, result("FAIL")) : done(res, 200, result("PASS"));
      }
      case "publish_skill": {
        if (needSkill() || !skill) return true;
        const body = JSON.parse(req.body) as Record<string, unknown>;
        if (!/^[a-zA-Z0-9._-]{1,50}$/.test(String(body.version_name))) return done(res, 400, { error: [{ loc: ["body", "version_name"], msg: "invalid", type: "value_error" }] });
        if (body.validation_token !== `token-${skill.id}`) return done(res, 400, { error: "validation_token_invalid" });
        fake.published.push(body);
        return done(res, 200, { msg: "ok", public_skill_id: publicSkillOf(skill.id), public_version_id: OTHER_VERSION, version_name: body.version_name, source_version_id: vid });
      }
      default:
        return false;
    }
  };
  return fake;
}
