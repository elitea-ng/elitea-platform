import { mkdtemp, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { browserFollows, startDeployment, type Deployment, type Options } from "./deployment.ts";
import { run, type Setup } from "./harness.ts";

export interface World {
  deployment: Deployment;
  dir: string;
  env: Record<string, string>;
  /** Signs in the way a person does: the browser follows the authorize address. */
  signIn(): Promise<void>;
  /** The stored session record, as the file holds it. */
  session(): Promise<{ origin: string; credentials: { access: string; refresh: string; expires: number } }>;
  /** Makes the stored access token old, as the passing of time does. */
  age(): Promise<void>;
  setup(extra?: Partial<Setup>): Setup;
}

export async function inWorld(options: Options, body: (world: World) => Promise<void>): Promise<void> {
  const deployment = await startDeployment(options);
  const dir = await mkdtemp(join(tmpdir(), "elitea-cli-"));
  const env = { ELITEA_CONFIG_DIR: dir, ELITEA_URL: deployment.origin, PATH: process.env.PATH ?? "" };
  const file = join(dir, "session.json");
  const world: World = {
    deployment,
    dir,
    env,
    setup: (extra = {}) => ({ env, ...extra }),
    async signIn() {
      const result = await run({ env, openBrowser: async (url) => { void browserFollows(deployment, url); return true; } }, "login");
      if (result.code !== 0) throw new Error(`login failed: ${result.err}`);
    },
    session: async () => JSON.parse(await readFile(file, "utf8")),
    async age() {
      const stored = await world.session();
      stored.credentials.expires = Date.now() - 1_000;
      await writeFile(file, JSON.stringify(stored), { mode: 0o600 });
    },
  };
  try {
    await body(world);
  } finally {
    await deployment.close();
    await rm(dir, { recursive: true, force: true });
  }
}
