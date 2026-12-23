/** What a command needs from its surroundings, so a test can run one in this process and a real run uses the terminal. */
import type { Env } from "./paths.ts";

export interface Io {
  /** Standard output: only what a script takes (an answer, a token, JSON). */
  out(text: string): void;
  /** Standard error: everything meant for a person. */
  err(text: string): void;
  stdinIsTTY: boolean;
  /** All of standard input (a question from a pipe). */
  readAll(): Promise<string>;
  /** The next line of standard input, or null when it ends; stops waiting when `signal` aborts. */
  readLine(signal: AbortSignal): Promise<string | null>;
}

export interface Runtime {
  env: Env;
  cwd: string;
  io: Io;
  /** Aborted by Ctrl-C. */
  signal: AbortSignal;
  /** Opens a page in the browser; false when it could not. */
  openBrowser(url: string): Promise<boolean>;
  /** How long a browser sign-in waits (tests shorten it). */
  loginTimeoutMs?: number;
  /** First step of the core's reconnect delays (tests shorten it). */
  stepMs?: number;
}
