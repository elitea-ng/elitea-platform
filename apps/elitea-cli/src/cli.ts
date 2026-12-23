#!/usr/bin/env node
/** The process: the terminal, Ctrl-C and the exit code. Everything else is in main.ts. */
import { createInterface } from "node:readline";
import { main } from "./main.ts";
import { openBrowser } from "./browser.ts";
import type { Io } from "./io.ts";
import "./profile.ts";

const write = (stream: NodeJS.WriteStream) => (text: string) => {
  // A closed pipe (`elitea ask ... | head`) is the reader's choice, not an error of ours.
  try {
    stream.write(text);
  } catch { /* ignored */ }
};
process.stdout.on("error", () => undefined);
process.stderr.on("error", () => undefined);

const io: Io = {
  out: write(process.stdout),
  err: write(process.stderr),
  stdinIsTTY: process.stdin.isTTY === true,
  readAll: async () => {
    const chunks: Buffer[] = [];
    for await (const chunk of process.stdin) chunks.push(chunk as Buffer);
    return Buffer.concat(chunks).toString("utf8");
  },
  readLine: (signal) => new Promise((resolve) => {
    const lines = createInterface({ input: process.stdin });
    const done = (line: string | null) => {
      signal.removeEventListener("abort", onAbort);
      lines.close();
      process.stdin.pause();
      resolve(line);
    };
    const onAbort = () => done(null);
    signal.addEventListener("abort", onAbort, { once: true });
    lines.once("line", (line) => done(line));
    lines.once("close", () => done(null));
  }),
};

// First Ctrl-C stops waiting (a run goes on at the server); a second ends the process at once.
const interrupt = new AbortController();
const onSignal = () => {
  if (interrupt.signal.aborted) process.exit(130);
  process.stderr.write("\nStopping...\n");
  interrupt.abort();
};
process.on("SIGINT", onSignal);
process.on("SIGTERM", onSignal);

process.exitCode = await main(process.argv.slice(2), {
  env: process.env,
  cwd: process.cwd(),
  io,
  signal: interrupt.signal,
  openBrowser,
});
// Anything still open (a keep-alive socket, standard input) must not hold the process.
await Promise.all([process.stdout, process.stderr].map((stream) => new Promise<void>((resolve) => stream.write("", () => resolve()))));
process.exit(process.exitCode);
