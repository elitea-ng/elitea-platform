import assert from "node:assert/strict";
import { test } from "node:test";
import { startLoopbackCallback } from "../src/loopback.ts";

const base = { path: "/oauth/callback", state: "st", issuer: "https://issuer.example.com" };

async function get(url: string): Promise<{ status: number; text: string }> {
  const response = await fetch(url);
  return { status: response.status, text: await response.text() };
}

test("loopback: a valid callback completes the code and serves the success page", async () => {
  const seen: string[] = [];
  const cb = await startLoopbackCallback({ ...base, complete: async (code) => { seen.push(code); return { ok: code }; } });
  try {
    const page = await get(`${cb.redirectUri}?code=abc&state=st&iss=${encodeURIComponent(base.issuer)}`);
    assert.equal(page.status, 200);
    assert.match(page.text, /Signed in to Elitea AI/);
    assert.deepEqual(await cb.wait(), { ok: "abc" });
    assert.deepEqual(seen, ["abc"]);
  } finally {
    cb.close();
  }
});

test("loopback: a state mismatch is refused and does not complete", async () => {
  let completed = false;
  const cb = await startLoopbackCallback({ ...base, complete: async () => { completed = true; } });
  try {
    const page = await get(`${cb.redirectUri}?code=abc&state=other&iss=${encodeURIComponent(base.issuer)}`);
    assert.equal(page.status, 400);
    assert.equal(completed, false);
  } finally {
    cb.close();
  }
});

test("loopback: an issuer mismatch or a missing iss is refused", async () => {
  const cb = await startLoopbackCallback({ ...base, complete: async () => "never" });
  try {
    assert.equal((await get(`${cb.redirectUri}?code=abc&state=st&iss=https%3A%2F%2Fevil.example.com`)).status, 400);
    assert.equal((await get(`${cb.redirectUri}?code=abc&state=st`)).status, 400);
  } finally {
    cb.close();
  }
});

test("loopback: a second callback is a 409 and the first result stands", async () => {
  const cb = await startLoopbackCallback({ ...base, complete: async () => "first" });
  try {
    const url = `${cb.redirectUri}?code=abc&state=st&iss=${encodeURIComponent(base.issuer)}`;
    assert.equal((await get(url)).status, 200);
    assert.equal((await get(url)).status, 409);
    assert.equal(await cb.wait(), "first");
  } finally {
    cb.close();
  }
});

test("loopback: an authorization error rejects the wait and escapes the page text", async () => {
  const cb = await startLoopbackCallback({ ...base, complete: async () => "never" });
  try {
    const url = `${cb.redirectUri}?state=st&iss=${encodeURIComponent(base.issuer)}&error=access_denied&error_description=${encodeURIComponent("<b>no</b>")}`;
    const page = await get(url);
    assert.equal(page.status, 400);
    assert.ok(!page.text.includes("<b>no</b>"));
    await assert.rejects(() => cb.wait(), /authorization failed/);
  } finally {
    cb.close();
  }
});

test("loopback: a failing code exchange answers 502 and rejects the wait", async () => {
  const cb = await startLoopbackCallback({ ...base, complete: async () => { throw new Error("exchange broke"); } });
  try {
    const page = await get(`${cb.redirectUri}?code=abc&state=st&iss=${encodeURIComponent(base.issuer)}`);
    assert.equal(page.status, 502);
    await assert.rejects(() => cb.wait(), /exchange broke/);
  } finally {
    cb.close();
  }
});

test("loopback: abort rejects the wait; close() frees the port", async () => {
  const controller = new AbortController();
  const cb = await startLoopbackCallback({ ...base, signal: controller.signal, complete: async () => "x" });
  const url = cb.redirectUri;
  controller.abort();
  await assert.rejects(() => cb.wait(), /cancelled/);
  cb.close();
  await assert.rejects(() => fetch(url));
});

test("loopback: other paths are 404", async () => {
  const cb = await startLoopbackCallback({ ...base, complete: async () => "x" });
  try {
    assert.equal((await get(cb.redirectUri.replace("/oauth/callback", "/nope"))).status, 404);
  } finally {
    cb.close();
  }
});
