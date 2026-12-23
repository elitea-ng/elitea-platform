import assert from "node:assert/strict";
import { test } from "node:test";
import { mkdtemp, writeFile, mkdir, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { ProjectResolver } from "../src/projects.ts";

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
      "/social/author": { status: 200, body: { id: "42", personal_project_id: "7" } },
      "/projects/project/default/1": { status: 200, body: [
        { id: 1, name: "Home", suspended: false },
        { id: 7, name: "Personal", suspended: false },
        { id: 9, name: "Suspended", suspended: true },
      ] },
    });
    const resolver = new ProjectResolver(() => client, dir, "https://elitea.example.com");
    const resolution = await resolver.resolve();
    assert.equal(resolution.project?.id, 7);
    assert.equal(resolution.personalProjectId, 7);
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
});

test("resolve: selection persisted wins over the personal default", async () => {
  const dir = await tempDir();
  await mkdir(dir, { recursive: true });
  await writeFile(join(dir, "projects.json"), JSON.stringify({
    origin: "https://elitea.example.com",
    userId: "42",
    selectedProjectId: 5,
  }));
  try {
    const client = makeClient({
      "/social/author": { status: 200, body: { id: "42", personal_project_id: "7" } },
      "/projects/project/default/1": { status: 200, body: [
        { id: 5, name: "Work", suspended: false },
        { id: 7, name: "Personal", suspended: false },
      ] },
    });
    const resolver = new ProjectResolver(() => client, dir, "https://elitea.example.com");
    const resolution = await resolver.resolve();
    assert.equal(resolution.project?.id, 5);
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
    userId: "42",
    selectedProjectId: 5,
  }));
  try {
    const client = makeClient({
      "/social/author": { status: 200, body: { id: "42", personal_project_id: "7" } },
      "/projects/project/default/1": { status: 200, body: [
        { id: 5, name: "Work", suspended: true },
        { id: 7, name: "Personal", suspended: false },
      ] },
    });
    const resolver = new ProjectResolver(() => client, dir, "https://elitea.example.com");
    const resolution = await resolver.resolve();
    assert.equal(resolution.project?.id, 7);
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
});

test("resolve: no project is returned when every project is suspended", async () => {
  const dir = await tempDir();
  try {
    const client = makeClient({
      "/social/author": { status: 200, body: { id: "42", personal_project_id: "7" } },
      "/projects/project/default/1": { status: 200, body: [
        { id: 1, name: "Home", suspended: true },
        { id: 7, name: "Personal", suspended: true },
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
      "/social/author": { status: 200, body: { id: "42", personal_project_id: "7" } },
      "/projects/project/default/1": { status: 200, body: [
        { id: 5, name: "Work", suspended: false },
        { id: 7, name: "Personal", suspended: false },
      ] },
    });
    const resolver = new ProjectResolver(() => client, dir, "https://elitea.example.com");
    const switched = await resolver.switch(5);
    assert.equal(switched?.id, 5);
    const state = JSON.parse(await (await import("node:fs/promises")).readFile(join(dir, "projects.json"), "utf8"));
    assert.equal(state.selectedProjectId, 5);
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
});

test("switch: an unknown id returns null", async () => {
  const dir = await tempDir();
  try {
    const client = makeClient({
      "/social/author": { status: 200, body: { id: "42", personal_project_id: "7" } },
      "/projects/project/default/1": { status: 200, body: [
        { id: 5, name: "Work", suspended: false },
      ] },
    });
    const resolver = new ProjectResolver(() => client, dir, "https://elitea.example.com");
    assert.equal(await resolver.switch(999), null);
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
});
