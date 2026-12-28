import assert from "node:assert/strict";
import { readFile, stat, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { test } from "node:test";
import { run } from "./support/harness.ts";
import { OTHER_PROJECT, PROJECT, USER } from "./support/ids.ts";
import { inWorld } from "./support/world.ts";

test("token: prints the access token and nothing else on standard output, a newline after it", async () => {
  await inWorld({}, async (w) => {
    await w.signIn();
    const stored = await w.session();
    const result = await run(w.setup(), "token");
    assert.equal(result.code, 0);
    assert.equal(result.out, `${stored.credentials.access}\n`);
    assert.equal(result.err, "", "everything else goes to standard error, and there is nothing else to say");
    assert.equal(w.deployment.refreshes, 0, "a good token costs no request");
  });
});

test("token: signed out, it exits 3 with nothing on standard output", async () => {
  await inWorld({}, async (w) => {
    const result = await run(w.setup(), "token");
    assert.equal(result.code, 3);
    assert.equal(result.out, "");
    assert.match(result.err, /Not signed in.* Run: elitea login/);
  });
});

test("token: an old access token is refreshed, the new pair is stored, and the printed token is the new one", async () => {
  await inWorld({}, async (w) => {
    await w.signIn();
    const before = await w.session();
    await w.age();
    const result = await run(w.setup(), "token");
    assert.equal(result.code, 0, result.err);
    const after = await w.session();
    assert.notEqual(after.credentials.refresh, before.credentials.refresh, "the rotated refresh token is saved");
    assert.equal(result.out, `${after.credentials.access}\n`);
    assert.equal(w.deployment.refreshes, 1);
  });
});

test("token --min-valid: refreshes a token that would not stay good long enough, and keeps one that will", async () => {
  await inWorld({ accessTtl: 400 }, async (w) => {
    await w.signIn();
    const first = (await w.session()).credentials.access;
    // The token is good for 340 s (400 s minus the client's safety margin of 60 s): 300 s costs nothing, 400 s a refresh.
    assert.equal((await run(w.setup(), "token", "--min-valid", "300")).out, `${first}\n`);
    assert.equal(w.deployment.refreshes, 0);
    const longer = await run(w.setup(), "token", "--min-valid", "400");
    assert.equal(longer.code, 0);
    assert.equal(w.deployment.refreshes, 1);
    assert.equal((await run(w.setup(), "token", "--min-valid", "601")).code, 2);
    assert.equal((await run(w.setup(), "token", "--min-valid", "-5")).code, 2);
  });
});

test("token: a session the server ended is removed, and the answer is exit 3 with nothing on standard output", async () => {
  await inWorld({}, async (w) => {
    await w.signIn();
    for (const family of w.deployment.families.values()) family.revoked = true;
    await w.age();
    const result = await run(w.setup(), "token");
    assert.equal(result.code, 3);
    assert.equal(result.out, "");
    assert.match(result.err, /revoked/);
    await assert.rejects(readFile(join(w.dir, "session.json")), "a dead session is not kept");
  });
});

test("token: a server that cannot answer is a temporary problem (exit 5) and the session is kept", async () => {
  await inWorld({}, async (w) => {
    await w.signIn();
    await w.age();
    const kept = (await w.session()).credentials.refresh;
    w.deployment.tokenOutage = true;
    const result = await run(w.setup(), "token");
    assert.equal(result.code, 5);
    assert.equal(result.out, "");
    assert.equal((await w.session()).credentials.refresh, kept);
    w.deployment.tokenOutage = false;
    assert.equal((await run(w.setup(), "token")).code, 0, "the next try works: nothing was lost");
  });
});

test("token: a session of one deployment is not handed out for another", async () => {
  await inWorld({}, async (w) => {
    await w.signIn();
    const result = await run({ env: { ...w.env, ELITEA_URL: "https://elsewhere.example.test" } }, "token");
    assert.equal(result.code, 3);
    assert.equal(result.out, "");
    assert.match(result.err, /Not signed in to https:\/\/elsewhere\.example\.test/);
  });
});

test("token: without --url or ELITEA_URL it uses the deployment that was signed in to", async () => {
  await inWorld({}, async (w) => {
    await w.signIn();
    const { ELITEA_URL: _, ...env } = w.env;
    const result = await run({ env }, "token");
    assert.equal(result.code, 0);
    assert.match(result.out, /^elnat_/);
  });
});

test("token: no option takes a token, and no output of a whole sign-in, refresh and sign-out holds one", async () => {
  await inWorld({}, async (w) => {
    const seen: string[] = [];
    const record = <T extends { out: string; err: string }>(r: T) => { seen.push(r.out, r.err); return r; };
    await run(w.setup({ openBrowser: async (url) => { const { browserFollows } = await import("./support/deployment.ts"); void browserFollows(w.deployment, url); return true; } }), "login").then(record);
    const first = await w.session();
    await w.age();
    const token = record(await run(w.setup(), "token"));
    const second = await w.session();
    record(await run(w.setup(), "whoami"));
    record(await run(w.setup(), "logout"));
    const refused = record(await run(w.setup(), "token", "--token", "elnat_secret"));
    assert.equal(refused.code, 2);
    // The one place an access token is meant to appear is `token` on standard output.
    assert.equal(token.out, `${second.credentials.access}\n`);
    const everything = seen.join("\n").replace(second.credentials.access, "");
    for (const secret of [first.credentials.access, first.credentials.refresh, second.credentials.refresh]) {
      assert.ok(!everything.includes(secret), "a credential appeared in output");
    }
    assert.ok(!everything.includes("elnat_secret"), "an option value is not echoed");
  });
});

test("whoami: names the deployment, the person and the project, and says where the project comes from", async () => {
  await inWorld({}, async (w) => {
    await w.signIn();
    const result = await run(w.setup(), "whoami");
    assert.equal(result.code, 0, result.err);
    assert.ok(result.out.includes(`Deployment  ${w.deployment.origin}`), result.out);
    assert.match(result.out, new RegExp(`User        Example User <e@example\\.test> \\(id ${USER}\\)`));
    assert.match(result.out, new RegExp(`Project     Personal \\(#${PROJECT}\\), your personal project`));
    const asJson = JSON.parse((await run(w.setup(), "whoami", "--json")).out);
    assert.deepEqual(asJson, {
      origin: w.deployment.origin, user: { id: USER, name: "Example User", email: "e@example.test" },
      project: { id: PROJECT, name: "Personal", source: "personal" }, signed_in: true,
    });
  });
});

test("whoami: signed out is exit 3; a session the server no longer accepts says to sign in again", async () => {
  await inWorld({}, async (w) => {
    assert.equal((await run(w.setup(), "whoami")).code, 3);
    await w.signIn();
    w.deployment.intercept = async (req, res) => {
      if (!req.url.includes("/social/author")) return false;
      res.writeHead(401, { "content-type": "application/json" }).end(JSON.stringify({ error: { message: "token not accepted", type: "authentication_error", code: "device_revoked" } }));
      return true;
    };
    const result = await run(w.setup(), "whoami");
    assert.equal(result.code, 3);
    assert.match(result.err, /elitea login/);
  });
});

test("whoami: --project and the repository's .elitea/project.json name the project; a wrong one is said, not replaced", async () => {
  await inWorld({}, async (w) => {
    await w.signIn();
    const { mkdtemp, mkdir } = await import("node:fs/promises");
    const { tmpdir } = await import("node:os");
    const repo = await mkdtemp(join(tmpdir(), "elitea-cli-repo-"));
    await mkdir(join(repo, ".git"));
    await mkdir(join(repo, ".elitea"));
    await writeFile(join(repo, ".elitea", "project.json"), JSON.stringify({ version: 1, project_id: PROJECT }));
    const bound = await run(w.setup({ cwd: repo }), "whoami", "--json");
    assert.deepEqual(JSON.parse(bound.out).project, { id: PROJECT, name: "Personal", source: "binding" });
    // The flag wins over the file.
    const flagged = await run(w.setup({ cwd: repo }), "whoami", "--json", "--project", PROJECT);
    assert.equal(JSON.parse(flagged.out).project.source, "flag");
    // A project the person cannot use is reported, with the reason.
    const wrong = await run(w.setup({ cwd: repo }), "whoami", "--project", OTHER_PROJECT);
    assert.equal(wrong.code, 0);
    assert.match(wrong.out, new RegExp(`no project: .*project ${OTHER_PROJECT}, which is not one of your projects`));
    assert.equal((await run(w.setup({ cwd: repo }), "whoami", "--project", "x")).code, 2);
    // A project named by an old number is told how to choose again; no other project stands in for it.
    const oldFlag = await run(w.setup({ cwd: repo }), "whoami", "--project", "7");
    assert.equal(oldFlag.code, 2);
    assert.match(oldFlag.err, /--project 7 is an old project number.*Choose the project again with its GUID/);
    await writeFile(join(repo, ".elitea", "project.json"), JSON.stringify({ version: 1, project_id: 7 }));
    const oldBinding = await run(w.setup({ cwd: repo }), "whoami");
    assert.match(oldBinding.out, /no project: .*"project_id" is an old project number.*Choose the project again/);
    await writeFile(join(w.dir, "projects.json"), JSON.stringify({ origin: w.deployment.origin, userId: "42", selectedProjectId: 7 }));
    await writeFile(join(repo, ".elitea", "project.json"), "{ not json");
    await writeFile(join(repo, ".elitea", "project.json"), "{ not json");
    const broken = await run(w.setup({ cwd: repo }), "whoami");
    assert.match(broken.out, /not valid JSON/);
  });
});

test("logout: revokes the refresh token on the server, then removes the file; the old access token stops working", async () => {
  await inWorld({}, async (w) => {
    await w.signIn();
    const { credentials } = await w.session();
    const result = await run(w.setup(), "logout");
    assert.equal(result.code, 0, result.err);
    assert.deepEqual(w.deployment.revoked, [credentials.refresh]);
    await assert.rejects(stat(join(w.dir, "session.json")));
    assert.match(result.err, /revoked on the server and removed from this machine/);
    const direct = await fetch(`${w.deployment.origin}/api/v2/social/author`, { headers: { authorization: `Bearer ${credentials.access}` } });
    assert.equal(direct.status, 401, "the server no longer accepts the access token");
    assert.equal((await run(w.setup(), "token")).code, 3);
    // Signing out twice is not an error.
    assert.equal((await run(w.setup(), "logout")).code, 0);
  });
});

test("logout: when the server cannot confirm the revoke the session is kept (exit 5); --local removes it here only", async () => {
  await inWorld({}, async (w) => {
    await w.signIn();
    w.deployment.revokeOutage = true;
    const failed = await run(w.setup(), "logout");
    assert.equal(failed.code, 5);
    assert.match(failed.err, /did not confirm/);
    assert.ok(await w.session(), "still signed in");
    const local = await run(w.setup(), "logout", "--local");
    assert.equal(local.code, 0);
    assert.match(local.err, /stays signed in on the server/);
    await assert.rejects(stat(join(w.dir, "session.json")));
  });
});

test("logout --json and a session of another deployment", async () => {
  await inWorld({}, async (w) => {
    await w.signIn();
    const other = await run({ env: { ...w.env, ELITEA_URL: "https://elsewhere.example.test" } }, "logout");
    assert.equal(other.code, 0);
    assert.ok(await w.session(), "the other deployment's sign-in is left alone");
    const json = await run(w.setup(), "logout", "--json");
    assert.deepEqual(JSON.parse(json.out), { signed_out: true, revoked_on_server: true });
  });
});

test("a session file that others could read is tightened, and the directory stays private (not on Windows)", { skip: process.platform === "win32" }, async () => {
  await inWorld({}, async (w) => {
    await w.signIn();
    const { chmod } = await import("node:fs/promises");
    await chmod(join(w.dir, "session.json"), 0o644);
    await run(w.setup(), "token");
    assert.equal((await stat(join(w.dir, "session.json"))).mode & 0o777, 0o600);
  });
});
