import assert from "node:assert/strict";
import { test } from "node:test";
import { mkdtemp, writeFile, mkdir, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { ProjectResolver } from "../src/projects.ts";
import { NIL_OBJECT_ID } from "../src/ids.ts";
import { PROJECT, OTHER_PROJECT, THIRD_PROJECT, FOURTH_PROJECT, USER } from "./support/ids.ts";

const LIST = `/projects/project/default/${NIL_OBJECT_ID}`;

function makeClient(routes: Record<string, { status: number; body: unknown }>) {
  return {
    async get<T>(path: string): Promise<T> {
      const match = routes[path];
      if (!match) throw new Error(`unexpected path: ${path}`);
      if (match.status >= 400) {
        const { ApiError, kindForStatus } = await import("../src/api.ts");
        throw new ApiError(kindForStatus(match.status), `${match.status}`, match.status);
      }
      return match.body as T;
    },
  } as never;
}

async function tempDir() {
  return mkdtemp(join(tmpdir(), "pi-elitea-proj-"));
}

test("resolve: a personal project is preferred over the first non-suspended", async () => {
  const dir = await tempDir();
  try {
    const client = makeClient({
      "/social/author": { status: 200, body: { id: USER, personal_project_id: PROJECT } },
      [LIST]: { status: 200, body: [
        { id: OTHER_PROJECT, name: "Home", suspended: false },
        { id: PROJECT, name: "Personal", suspended: false },
        { id: FOURTH_PROJECT, name: "Suspended", suspended: true },
      ] },
    });
    const resolver = new ProjectResolver(() => client, dir, "https://elitea.example.com");
    const resolution = await resolver.resolve();
    assert.equal(resolution.project?.id, PROJECT);
    assert.equal(resolution.personalProjectId, PROJECT);
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
});

test("resolve: selection persisted wins over the personal default", async () => {
  const dir = await tempDir();
  await mkdir(dir, { recursive: true });
  await writeFile(join(dir, "projects.json"), JSON.stringify({
    origin: "https://elitea.example.com",
    userId: USER,
    selectedProjectId: THIRD_PROJECT,
  }));
  try {
    const client = makeClient({
      "/social/author": { status: 200, body: { id: USER, personal_project_id: PROJECT } },
      [LIST]: { status: 200, body: [
        { id: THIRD_PROJECT, name: "Work", suspended: false },
        { id: PROJECT, name: "Personal", suspended: false },
      ] },
    });
    const resolver = new ProjectResolver(() => client, dir, "https://elitea.example.com");
    const resolution = await resolver.resolve();
    assert.equal(resolution.project?.id, THIRD_PROJECT);
    assert.equal(resolution.selected, true);
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
});

test("resolve: a suspended selection falls back to the personal project", async () => {
  const dir = await tempDir();
  await mkdir(dir, { recursive: true });
  await writeFile(join(dir, "projects.json"), JSON.stringify({
    origin: "https://elitea.example.com",
    userId: USER,
    selectedProjectId: THIRD_PROJECT,
  }));
  try {
    const client = makeClient({
      "/social/author": { status: 200, body: { id: USER, personal_project_id: PROJECT } },
      [LIST]: { status: 200, body: [
        { id: THIRD_PROJECT, name: "Work", suspended: true },
        { id: PROJECT, name: "Personal", suspended: false },
      ] },
    });
    const resolver = new ProjectResolver(() => client, dir, "https://elitea.example.com");
    const resolution = await resolver.resolve();
    assert.equal(resolution.project?.id, PROJECT);
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
});

test("resolve: no project is returned when every project is suspended", async () => {
  const dir = await tempDir();
  try {
    const client = makeClient({
      "/social/author": { status: 200, body: { id: USER, personal_project_id: PROJECT } },
      [LIST]: { status: 200, body: [
        { id: OTHER_PROJECT, name: "Home", suspended: true },
        { id: PROJECT, name: "Personal", suspended: true },
      ] },
    });
    const resolver = new ProjectResolver(() => client, dir, "https://elitea.example.com");
    const resolution = await resolver.resolve();
    assert.equal(resolution.project, null);
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
});

test("switch: persists the selection and returns the match", async () => {
  const dir = await tempDir();
  try {
    const client = makeClient({
      "/social/author": { status: 200, body: { id: USER, personal_project_id: PROJECT } },
      [LIST]: { status: 200, body: [
        { id: THIRD_PROJECT, name: "Work", suspended: false },
        { id: PROJECT, name: "Personal", suspended: false },
      ] },
    });
    const resolver = new ProjectResolver(() => client, dir, "https://elitea.example.com");
    const switched = await resolver.switch(THIRD_PROJECT);
    assert.equal(switched?.id, THIRD_PROJECT);
    const state = JSON.parse(await (await import("node:fs/promises")).readFile(join(dir, "projects.json"), "utf8"));
    assert.equal(state.selectedProjectId, THIRD_PROJECT);
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
});

test("switch: an unknown id returns null", async () => {
  const dir = await tempDir();
  try {
    const client = makeClient({
      "/social/author": { status: 200, body: { id: USER, personal_project_id: PROJECT } },
      [LIST]: { status: 200, body: [
        { id: THIRD_PROJECT, name: "Work", suspended: false },
      ] },
    });
    const resolver = new ProjectResolver(() => client, dir, "https://elitea.example.com");
    assert.equal(await resolver.switch(FOURTH_PROJECT), null);
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
});

test("resolve: a saved choice that is an old number is not replaced by another project", async () => {
  const dir = await tempDir();
  await writeFile(join(dir, "projects.json"), JSON.stringify({ origin: "https://elitea.example.com", userId: "42", selectedProjectId: 5 }));
  try {
    const client = makeClient({
      "/social/author": { status: 200, body: { id: USER, personal_project_id: PROJECT } },
      [LIST]: { status: 200, body: [{ id: PROJECT, name: "Personal", suspended: false }] },
    });
    const resolver = new ProjectResolver(() => client, dir, "https://elitea.example.com", { chooseAgain: "Say which one." });
    await assert.rejects(() => resolver.resolve(), (error: Error & { code?: string }) => /old number/.test(error.message) && /Say which one\./.test(error.message) && error.code === "project_override");
    // Choosing again repairs it: the old file is written over and the next resolution works.
    assert.equal((await resolver.switch(PROJECT))?.id, PROJECT);
    assert.equal((await resolver.resolve()).project?.id, PROJECT);
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
});

test("resolve: a saved choice of another deployment or person is ignored, also when it is an old number", async () => {
  const dir = await tempDir();
  await writeFile(join(dir, "projects.json"), JSON.stringify({ origin: "https://other.example.com", userId: "42", selectedProjectId: 5 }));
  try {
    const client = makeClient({
      "/social/author": { status: 200, body: { id: USER, personal_project_id: PROJECT } },
      [LIST]: { status: 200, body: [{ id: PROJECT, name: "Personal", suspended: false }] },
    });
    const resolver = new ProjectResolver(() => client, dir, "https://elitea.example.com");
    assert.equal((await resolver.resolve()).project?.id, PROJECT);
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
});

test("resolve: a project or a personal project that is an old number is not an id", async () => {
  const dir = await tempDir();
  try {
    const client = makeClient({
      "/social/author": { status: 200, body: { id: USER, personal_project_id: "7" } },
      [LIST]: { status: 200, body: [{ id: 7, name: "Old", suspended: false }, { id: "8", name: "Old text", suspended: false }, { id: PROJECT.toUpperCase(), name: "Upper", suspended: false }] },
    });
    const resolver = new ProjectResolver(() => client, dir, "https://elitea.example.com", { retryDelayMs: 1 });
    const resolution = await resolver.resolve();
    assert.deepEqual(resolution.projects.map((p) => p.id), [PROJECT]);
    assert.equal(resolution.personalProjectId, null);
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
});
