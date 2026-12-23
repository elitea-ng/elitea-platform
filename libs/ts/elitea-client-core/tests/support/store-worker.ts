// A real process for the token-store tests. Usage: store-worker.ts <mode> <json args>
//   hold     {path, holdMs, staleAfterMs?}     takes the lock, prints "held <ms>", releases after holdMs, prints "released <ms>" (the clock at each)
//   acquire  {path, timeoutMs, staleAfterMs?}  prints "acquired" or "locked"
//   cycle    {path, times}                     takes and releases the lock that many times, prints "done"
//   refresh  {path, origin}                    prints the access token a TokenSession hands out
import { FileTokenStore, TokenSession, TokenStoreError } from "../../src/index.ts";

const [mode, raw] = process.argv.slice(2);
const args = JSON.parse(raw ?? "{}") as Record<string, string | number>;
const out = (line: string) => process.stdout.write(`${line}\n`);

if (mode === "hold") {
  const store = new FileTokenStore(String(args.path), { staleAfterMs: Number(args.staleAfterMs ?? 120_000) });
  await store.withLock(async () => {
    out(`held ${Date.now()}`);
    await new Promise((resolve) => setTimeout(resolve, Number(args.holdMs)));
  });
  out(`released ${Date.now()}`);
} else if (mode === "acquire") {
  const store = new FileTokenStore(String(args.path), { lockTimeoutMs: Number(args.timeoutMs), staleAfterMs: Number(args.staleAfterMs ?? 120_000) });
  try {
    await store.withLock(async () => out("acquired"));
  } catch (error) {
    if (error instanceof TokenStoreError && error.kind === "locked") out("locked");
    else throw error;
  }
} else if (mode === "cycle") {
  const store = new FileTokenStore(String(args.path));
  for (let i = 0; i < Number(args.times); i++) await store.withLock(async () => undefined);
  out("done");
} else if (mode === "refresh") {
  const session = new TokenSession({ store: new FileTokenStore(String(args.path)), origin: String(args.origin), tokenEndpoint: `${args.origin}/token` });
  out(`token ${await session.accessToken()}`);
} else {
  throw new Error(`unknown mode ${mode}`);
}
