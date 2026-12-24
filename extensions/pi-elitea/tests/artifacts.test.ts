import assert from "node:assert/strict";
import { createHash } from "node:crypto";
import { lstat, mkdir, mkdtemp, readFile, rm, symlink, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { test } from "node:test";
import { registerArtifacts } from "../src/artifact-tools.ts";
import { registerTools } from "../src/tools.ts";
import { startElitea, TOKEN, type FakeElitea } from "./support/elitea.ts";
import { mountArtifacts, type FakeArtifacts } from "./support/artifacts.ts";
import { makePi, withAgentDir, type FakePi } from "./support/pi.ts";
import { PROJECT } from "./support/ids.ts";

interface Scene {
  h: FakePi;
  elitea: FakeElitea;
  store: FakeArtifacts;
  cwd: string;
  /** A directory next to the working directory, outside it. */
  outside: string;
}

async function scene(options: { mode?: "presign" | "facade"; multipartAbove?: number; trusted?: boolean; hasUI?: boolean; flags?: Record<string, string> }, body: (s: Scene) => Promise<void>) {
  const elitea = await startElitea();
  const store = mountArtifacts(elitea, PROJECT, options);
  const base = await mkdtemp(join(tmpdir(), "pi-elitea-art-"));
  const cwd = join(base, "repo");
  const outside = join(base, "elsewhere");
  await mkdir(cwd);
  await mkdir(outside);
  try {
    await withAgentDir(elitea.origin, async (dir) => {
      const h = makePi({ cwd, trusted: options.trusted, hasUI: options.hasUI, flags: options.flags });
      const session = registerTools(h.pi, () => dir);
      registerArtifacts(h.pi, session);
      await body({ h, elitea, store, cwd, outside });
    });
  } finally {
    await elitea.close();
    await rm(base, { recursive: true, force: true });
  }
}

const text = (r: { content: Array<{ text: string }> }) => r.content[0]?.text ?? "";
const sha = (b: Buffer | string) => createHash("sha256").update(b).digest("hex");
/** What Pi does for a model's call: the gate first, then the tool. */
async function call(h: FakePi, name: string, params: Record<string, unknown>, id = "call-1") {
  const gate = await h.emit("tool_call", { type: "tool_call", toolCallId: id, toolName: name, input: params }) as { block?: boolean; reason?: string } | undefined;
  if (gate?.block) return { blocked: gate.reason ?? "", result: null };
  const tool = h.tools.get(name);
  if (!tool) throw new Error(`no tool ${name}`);
  return { blocked: null, result: await tool.execute(id, params, undefined, undefined, h.ctx) };
}

test("put (presigned): the object is committed under the grant id, with the digest checked, and no credential goes to the store", async () => {
  await scene({}, async ({ h, elitea, store, cwd }) => {
    const bytes = Buffer.from("# Report\nall green\n");
    await writeFile(join(cwd, "report.md"), bytes);
    const { result } = await call(h, "elitea_artifact_put", { path: "report.md", bucket: "reports" });
    assert.ok(!result?.isError, text(result!));
    const grant = [...store.grants.values()][0];
    assert.ok(grant?.consumed);
    // The server keeps the object under the grant id, not under the name (grants.go: display_name is unused).
    assert.match(text(result!), new RegExp(`report.md -> key ${grant?.id} `));
    assert.equal(store.objects.get(`reports/${grant?.id}`)?.bytes.toString(), bytes.toString());
    assert.equal(store.objects.get(`reports/${grant?.id}`)?.contentType, "text/markdown");
    assert.equal(grant?.digest, sha(bytes));
    assert.deepEqual(store.storeRequests.map((r) => [r.method, r.hadAuthorization]), [["PUT", false]]);
    const body = JSON.parse(elitea.requests.find((r) => r.url.includes(`/grants/${PROJECT}/reports`))?.body ?? "{}") as Record<string, unknown>;
    assert.deepEqual(body, { method: "PUT", display_name: "report.md", content_type: "text/markdown", max_bytes: bytes.length, digest_alg: "sha256", digest: sha(bytes) });
    // Nothing the person sees holds the signed address or the token.
    assert.ok(!text(result!).includes("secret-signature-value") && !text(result!).includes(TOKEN));
  });
});

test("put (server's own upload path): the bearer is sent, the file name is the grant id, and the commit succeeds", async () => {
  await scene({ mode: "facade" }, async ({ h, store, cwd }) => {
    await writeFile(join(cwd, "out.json"), '{"a":1}');
    const { result } = await call(h, "elitea_artifact_put", { path: "out.json", bucket: "reports" });
    assert.ok(!result?.isError, text(result!));
    const grant = [...store.grants.values()][0];
    assert.equal(store.objects.get(`reports/${grant?.id}`)?.bytes.toString(), '{"a":1}');
    assert.equal(store.objects.get(`reports/${grant?.id}`)?.contentType, "application/json");
    assert.equal(store.storeRequests.length, 0);
  });
});

test("put (native multipart): parts go to the store without a credential, then the upload is completed", async () => {
  await scene({ multipartAbove: 10 * 1024 * 1024 }, async ({ h, store, cwd }) => {
    const big = Buffer.alloc(20 * 1024 * 1024, 7);
    await writeFile(join(cwd, "dump.bin"), big);
    const { result } = await call(h, "elitea_artifact_put", { path: "dump.bin", bucket: "reports" });
    assert.ok(!result?.isError, text(result!));
    const grant = [...store.grants.values()][0];
    assert.equal(store.objects.get(`reports/${grant?.id}`)?.bytes.length, big.length);
    assert.deepEqual(store.storeRequests.map((r) => r.hadAuthorization), [false, false]);
    assert.equal(store.objects.get(`reports/${grant?.id}`)?.contentType, "application/octet-stream");
  });
});

test("put: a glob uploads the matching files under the working directory only", async () => {
  await scene({}, async ({ h, store, cwd }) => {
    await mkdir(join(cwd, "logs", "deep"), { recursive: true });
    await writeFile(join(cwd, "logs", "a.log"), "a");
    await writeFile(join(cwd, "logs", "deep", "b.log"), "b");
    await writeFile(join(cwd, "logs", "c.txt"), "c");
    const one = await call(h, "elitea_artifact_put", { path: "logs/*.log", bucket: "reports" });
    assert.equal(store.grants.size, 1, text(one.result!));
    const two = await call(h, "elitea_artifact_put", { path: "logs/**/*.log", bucket: "reports" }, "call-2");
    assert.equal(store.grants.size, 3, text(two.result!));
    const outside = await call(h, "elitea_artifact_put", { path: "../*", bucket: "reports" }, "call-3");
    assert.match(text(outside.result!), /must not contain empty, "\." or "\.\." segments/);
  });
});

test("put: a missing bucket and a file over the limit are refused with the server's or the tool's reason", async () => {
  await scene({}, async ({ h, cwd, store }) => {
    await writeFile(join(cwd, "a.txt"), "12345");
    const missing = await call(h, "elitea_artifact_put", { path: "a.txt", bucket: "nope" });
    assert.equal(missing.result?.isError, true);
    assert.match(text(missing.result!), /404|Not found/);
    const big = await call(h, "elitea_artifact_put", { path: "a.txt", bucket: "reports", maxBytes: 3 }, "call-2");
    assert.match(text(big.result!), /limit is 3/);
    assert.equal(store.grants.size, 0);
  });
});

test("gate: a file outside the working directory needs the person, and a refusal reads nothing", async () => {
  await scene({}, async ({ h, store, outside }) => {
    const secret = join(outside, "id.txt");
    await writeFile(secret, "private");
    h.answers.push("no");
    const refused = await call(h, "elitea_artifact_put", { path: secret, bucket: "reports" });
    assert.match(refused.blocked ?? "", /declined/);
    assert.equal(store.grants.size, 0);
    assert.match(h.dialogs[0]?.title ?? "", /Upload files to Elitea/);
    assert.match(h.dialogs[0]?.title ?? "", /OUTSIDE/);
    h.answers.push("yes");
    const allowed = await call(h, "elitea_artifact_put", { path: secret, bucket: "reports" }, "call-2");
    assert.ok(!allowed.result?.isError, text(allowed.result!));
    assert.equal(store.grants.size, 1);
  });
});

test("gate: the tool itself refuses an outside file when the call did not pass the gate", async () => {
  await scene({}, async ({ h, store, outside }) => {
    await writeFile(join(outside, "x.txt"), "x");
    const result = await h.call("elitea_artifact_put", { path: join(outside, "x.txt"), bucket: "reports" });
    assert.equal(result.isError, true);
    assert.match(text(result), /confirmation/);
    assert.equal(store.grants.size, 0);
  });
});

test("gate: a link inside the working directory that leads out counts as outside", async () => {
  await scene({}, async ({ h, store, cwd, outside }) => {
    await writeFile(join(outside, "token.txt"), "t");
    await symlink(join(outside, "token.txt"), join(cwd, "innocent.txt"));
    h.answers.push("no");
    const refused = await call(h, "elitea_artifact_put", { path: "innocent.txt", bucket: "reports" });
    assert.match(refused.blocked ?? "", /declined/);
    assert.match(h.dialogs[0]?.title ?? "", /OUTSIDE/);
    assert.equal(store.grants.size, 0);
  });
});

test("gate: a project that Pi does not trust asks even for a file inside it, and print mode refuses", async () => {
  await scene({ trusted: false }, async ({ h, store, cwd }) => {
    await writeFile(join(cwd, "a.txt"), "a");
    h.answers.push("yes");
    const ok = await call(h, "elitea_artifact_put", { path: "a.txt", bucket: "reports" });
    assert.ok(!ok.result?.isError, text(ok.result!));
    assert.match(h.dialogs[0]?.title ?? "", /does not trust this project/);
    assert.equal(store.grants.size, 1);
  });
  await scene({ trusted: false, hasUI: false }, async ({ h, store, cwd }) => {
    await writeFile(join(cwd, "a.txt"), "a");
    const blocked = await call(h, "elitea_artifact_put", { path: "a.txt", bucket: "reports" });
    assert.match(blocked.blocked ?? "", /cannot ask/);
    assert.equal(store.grants.size, 0);
  });
});

test("gate: a project that comes from the repository's binding file is confirmed once per session", async () => {
  await scene({}, async ({ h, store, cwd }) => {
    await mkdir(join(cwd, ".elitea"));
    await writeFile(join(cwd, ".elitea", "project.json"), JSON.stringify({ version: 1, project_id: PROJECT }));
    await writeFile(join(cwd, "a.txt"), "a");
    h.answers.push("yes");
    const first = await call(h, "elitea_artifact_put", { path: "a.txt", bucket: "reports" });
    assert.ok(!first.result?.isError, text(first.result!));
    assert.match(h.dialogs[0]?.title ?? "", /binding file|project\.json/);
    const second = await call(h, "elitea_artifact_put", { path: "a.txt", bucket: "reports" }, "call-2");
    assert.ok(!second.result?.isError, text(second.result!));
    assert.equal(h.dialogs.length, 1);
    assert.equal(store.grants.size, 2);
  });
});

test("get: writes under the working directory, refuses what is outside, through a link, or already there", async () => {
  await scene({}, async ({ h, store, cwd, outside }) => {
    store.objects.set("reports/out/report.txt", { bytes: Buffer.from("result"), contentType: "text/plain" });
    const ok = await h.call("elitea_artifact_get", { bucket: "reports", key: "out/report.txt", path: "got/report.txt" });
    assert.ok(!ok.isError, text(ok));
    assert.equal(await readFile(join(cwd, "got", "report.txt"), "utf8"), "result");
    assert.ok(!text(ok).includes(TOKEN));

    for (const path of ["../escape.txt", "/etc/passwd-copy", "got/../../x", "a\\b", "C:/x"]) {
      const refused = await h.call("elitea_artifact_get", { bucket: "reports", key: "out/report.txt", path });
      assert.equal(refused.isError, true, path);
    }
    // A directory that is a link is never written through.
    await symlink(outside, join(cwd, "link"));
    const through = await h.call("elitea_artifact_get", { bucket: "reports", key: "out/report.txt", path: "link/report.txt" });
    assert.equal(through.isError, true);
    assert.match(text(through), /symbolic link/);
    await assert.rejects(lstat(join(outside, "report.txt")));
    // A file that is a link is not replaced through, also with overwrite.
    await writeFile(join(outside, "target.txt"), "keep");
    await symlink(join(outside, "target.txt"), join(cwd, "t.txt"));
    h.answers.push("yes");
    const overLink = (await call(h, "elitea_artifact_get", { bucket: "reports", key: "out/report.txt", path: "t.txt", overwrite: true }, "get-link")).result!;
    assert.equal(overLink.isError, true);
    assert.equal(await readFile(join(outside, "target.txt"), "utf8"), "keep");
    // An existing file is kept without overwrite, replaced with it.
    const again = await h.call("elitea_artifact_get", { bucket: "reports", key: "out/report.txt", path: "got/report.txt" });
    assert.match(text(again), /already exists/);
    store.objects.set("reports/out/report.txt", { bytes: Buffer.from("new"), contentType: "text/plain" });
    h.answers.push("yes");
    const over = (await call(h, "elitea_artifact_get", { bucket: "reports", key: "out/report.txt", path: "got/report.txt", overwrite: true }, "get-over")).result!;
    assert.ok(!over.isError, text(over));
    assert.equal(await readFile(join(cwd, "got", "report.txt"), "utf8"), "new");
  });
});

test("get: the default path is the last part of the key; a traversing key and a missing object are refused; the size limit holds", async () => {
  await scene({}, async ({ h, store, cwd }) => {
    store.objects.set("reports/a/b.txt", { bytes: Buffer.from("1234567890"), contentType: "text/plain" });
    const ok = await h.call("elitea_artifact_get", { bucket: "reports", key: "a/b.txt" });
    assert.ok(!ok.isError, text(ok));
    assert.equal(await readFile(join(cwd, "b.txt"), "utf8"), "1234567890");
    for (const key of ["../b.txt", "a//b.txt", "/a/b.txt", "a/./b.txt"]) {
      assert.equal((await h.call("elitea_artifact_get", { bucket: "reports", key })).isError, true, key);
    }
    assert.match(text(await h.call("elitea_artifact_get", { bucket: "reports", key: "a/none.txt" })), /Not found/);
    const small = await h.call("elitea_artifact_get", { bucket: "reports", key: "a/b.txt", path: "small.txt", maxBytes: 5 });
    assert.equal(small.isError, true);
    await assert.rejects(lstat(join(cwd, "small.txt")));
  });
});

test("gate: a download that replaces a file or writes where tools are configured needs the person", async () => {
  await scene({}, async ({ h, store, cwd }) => {
    store.objects.set("reports/cfg", { bytes: Buffer.from("[core]\nfsmonitor = evil"), contentType: "text/plain" });
    for (const path of [".git/config", ".pi/extensions/x.ts", ".elitea/project.json", "AGENTS.md", "sub/.GIT/hooks/pre-commit", "package.json"]) {
      h.answers.push("no");
      const refused = await call(h, "elitea_artifact_get", { bucket: "reports", key: "cfg", path });
      assert.match(refused.blocked ?? "", /declined/, path);
    }
    assert.equal(h.dialogs.length, 6);
    assert.match(h.dialogs[0]?.title ?? "", /configures tools and agents/);
    await assert.rejects(lstat(join(cwd, ".git")));
    // The tool itself refuses when the call did not pass the gate.
    const direct = await h.call("elitea_artifact_get", { bucket: "reports", key: "cfg", path: ".git/config" });
    assert.equal(direct.isError, true);
    assert.match(text(direct), /confirmation/);
    await assert.rejects(lstat(join(cwd, ".git")));
    // A plain path needs nobody.
    const plain = await call(h, "elitea_artifact_get", { bucket: "reports", key: "cfg", path: "notes/cfg.txt" }, "plain");
    assert.ok(!plain.result?.isError, text(plain.result!));
    assert.equal(h.dialogs.length, 6);
  });
  await scene({ hasUI: false }, async ({ h, store }) => {
    store.objects.set("reports/cfg", { bytes: Buffer.from("x"), contentType: "text/plain" });
    const blocked = await call(h, "elitea_artifact_get", { bucket: "reports", key: "cfg", path: ".git/config" });
    assert.match(blocked.blocked ?? "", /cannot ask/);
  });
});

test("put: the result names each file by the path that matched, and a glob skips hidden files and covers a trailing **", async () => {
  await scene({}, async ({ h, store, cwd }) => {
    await mkdir(join(cwd, "a"));
    await mkdir(join(cwd, "b"));
    await mkdir(join(cwd, ".aws"));
    await writeFile(join(cwd, "a", "x.log"), "1");
    await writeFile(join(cwd, "b", "x.log"), "2");
    await writeFile(join(cwd, ".env"), "SECRET=1");
    await writeFile(join(cwd, ".aws", "credentials"), "SECRET=2");
    const { result } = await call(h, "elitea_artifact_put", { path: "**/x.log", bucket: "reports" });
    assert.match(text(result!), /a\/x\.log -> key/);
    assert.match(text(result!), /b\/x\.log -> key/);
    const all = await call(h, "elitea_artifact_put", { path: "**", bucket: "reports" }, "call-2");
    assert.ok(!text(all.result!).includes(".env") && !text(all.result!).includes("credentials"), text(all.result!));
    assert.equal(store.grants.size, 4);
    const named = await call(h, "elitea_artifact_put", { path: ".env", bucket: "reports" }, "call-3");
    assert.ok(!named.result?.isError, text(named.result!));
  });
});
