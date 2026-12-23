/** A command run in this process, with its standard streams captured. */
import { main } from "../../src/main.ts";
import type { Io, Runtime } from "../../src/io.ts";
import "../../src/profile.ts";

export interface Captured {
  code: number;
  out: string;
  err: string;
}

/** One line the person types at the prompt; it sees what the command has printed so far. After the last one the input ends. */
export type Typed = (printed: () => string, signal: AbortSignal) => Promise<string | null>;

export interface Setup {
  env: Record<string, string>;
  cwd?: string;
  stdin?: string[];
  /** What the person types at the prompt, one entry per line. */
  typed?: Typed | Typed[];
  stdinIsTTY?: boolean;
  openBrowser?: (url: string) => Promise<boolean>;
  signal?: AbortSignal;
  loginTimeoutMs?: number;
}

export async function run(setup: Setup, ...argv: string[]): Promise<Captured> {
  const out: string[] = [];
  const err: string[] = [];
  const lines = [...(setup.stdin ?? [])];
  const typing = setup.typed === undefined ? undefined : [...(Array.isArray(setup.typed) ? setup.typed : [setup.typed])];
  const io: Io = {
    out: (text) => out.push(text),
    err: (text) => err.push(text),
    stdinIsTTY: setup.stdinIsTTY ?? false,
    readAll: async () => lines.splice(0).join("\n"),
    readLine: (signal) => typing ? (typing.shift()?.(() => err.join(""), signal) ?? Promise.resolve(null)) : new Promise((resolve) => {
      const next = lines.shift();
      if (next !== undefined) return resolve(next);
      // Nothing was typed: wait, as a terminal does, until the sign-in no longer needs it.
      signal.addEventListener("abort", () => resolve(null), { once: true });
    }),
  };
  const rt: Runtime = {
    env: setup.env,
    cwd: setup.cwd ?? process.cwd(),
    io,
    signal: setup.signal ?? new AbortController().signal,
    openBrowser: setup.openBrowser ?? (async () => false),
    loginTimeoutMs: setup.loginTimeoutMs,
    stepMs: 5,
  };
  const code = await main(argv, rt);
  return { code, out: out.join(""), err: err.join("") };
}
