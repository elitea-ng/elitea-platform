// Capacity check of the mock model's load mode (ADR-0074 S0a, step 2).
//
//   node capacity-check.mjs --url http://127.0.0.1:8090 --streams 1200 [--pid <server pid>] [--out report.json]
//   node capacity-check.mjs --url http://a:8090,http://b:8090 --pid 111,222 --streams 1200     (replicas)
//
// Opens the given number of chat streams at once against a mock started with
// MOCK_LLM_LOAD=1, holds them until they end, and reports whether ONE process
// held them: how many were open at the same time (from the mock's own
// /__stats), the token rate every stream actually received against the rate it
// was promised, and the CPU and memory of the server process when --pid is
// given. The exit code is 0 when the report was produced and the streams all
// ended; it is NOT a verdict on capacity: the numbers are the result, and the
// profile of the load test decides how many replicas it needs (see
// apps/elitea-docs/src/content/docs/development/load-test.mdx).
//
// Standard library only.

import { spawnSync } from "node:child_process";
import { existsSync, readFileSync, writeFileSync } from "node:fs";
import http from "node:http";
import { fileURLToPath } from "node:url";

/** @param {number[]} sorted ascending */
export function percentile(sorted, p) {
  if (sorted.length === 0) return 0;
  const rank = Math.min(sorted.length - 1, Math.max(0, Math.ceil((p / 100) * sorted.length) - 1));
  return sorted[rank];
}

/** Count the `content` deltas in a block of SSE text, carrying a partial last line over. */
export function countTokens(state, text) {
  state.buffer += text;
  const lines = state.buffer.split("\n");
  state.buffer = lines.pop() ?? "";
  for (const line of lines) {
    if (line.startsWith("data: {") && line.includes('"content":"')) state.tokens += 1;
  }
}

function getJSON(url) {
  return new Promise((resolve, reject) => {
    http
      .get(url, (response) => {
        let raw = "";
        response.on("data", (c) => (raw += c));
        response.on("end", () => resolve(JSON.parse(raw)));
      })
      .on("error", reject);
  });
}

/**
 * Cumulative CPU seconds and the resident size of a process. `ps -o %cpu` is an
 * average over the whole life of the process on Linux, so it cannot show the
 * busiest second; the CPU time is read instead and differenced by the caller.
 */
function processUsage(pid) {
  if (existsSync(`/proc/${pid}/stat`)) {
    // Fields 14 and 15 are utime and stime in clock ticks (100 a second); the
    // command name in field 2 may hold spaces, so count from the closing ")".
    const stat = readFileSync(`/proc/${pid}/stat`, "utf8");
    const fields = stat.slice(stat.lastIndexOf(")") + 2).split(" ");
    const ticks = Number(fields[11]) + Number(fields[12]);
    const rssPages = Number(fields[21]);
    return { cpuSeconds: ticks / 100, rssMiB: (rssPages * 4096) / 1048576 };
  }
  // macOS: `ps` prints the CPU time as [[dd-]hh:]mm:ss.ss and the size in KiB.
  const out = spawnSync("ps", ["-o", "time=,rss=", "-p", String(pid)], { encoding: "utf8" });
  const [time, rss] = out.stdout.trim().split(/\s+/);
  if (!time) return null;
  const parts = time.split(":").map(Number);
  const cpuSeconds = parts.reduce((total, part) => total * 60 + part, 0);
  return Number.isFinite(cpuSeconds) ? { cpuSeconds, rssMiB: Number(rss) / 1024 } : null;
}

function openStream(base, agent) {
  return new Promise((resolve) => {
    const state = { buffer: "", tokens: 0 };
    const startedAt = process.hrtime.bigint();
    let firstTokenAt = null;
    const body = JSON.stringify({ model: "vllm/LOAD", stream: true, messages: [{ role: "user", content: "load" }] });
    const request = http.request(
      base + "/v1/chat/completions",
      { method: "POST", agent, headers: { "content-type": "application/json", "content-length": Buffer.byteLength(body) } },
      (response) => {
        response.setEncoding("utf8");
        response.on("data", (text) => {
          const before = state.tokens;
          countTokens(state, text);
          if (firstTokenAt === null && state.tokens > before) firstTokenAt = process.hrtime.bigint();
        });
        response.on("end", () => resolve(done(true)));
        response.on("error", () => resolve(done(false)));
      },
    );
    request.on("error", () => resolve(done(false)));
    request.end(body);

    function done(ok) {
      const seconds = Number(process.hrtime.bigint() - startedAt) / 1e9;
      const first = firstTokenAt === null ? null : Number(firstTokenAt - startedAt) / 1e9;
      return { ok, tokens: state.tokens, seconds, firstTokenSeconds: first };
    }
  });
}

const MIN_WINDOW_SECONDS = 0.5;

export async function run({ urls, streams, pids, tokensPerSecond, turnSeconds }) {
  const agent = new http.Agent({ keepAlive: false, maxSockets: Infinity });
  await Promise.all(urls.map(fetchReset));
  /** @type {{cpuPercent:number, rssMiB:number}[][]} */
  const perProcess = pids.map(() => []);
  // The CPU is the difference of the cumulative CPU time over the wall time
  // between two readings. A late timer can be followed at once by the next one,
  // which leaves a very short interval and an inflated value, so a reading that
  // is under MIN_WINDOW_SECONDS after the last kept one is skipped: its CPU time
  // is not lost, it joins the next window.
  const first = pids.map((pid) => ({ at: Date.now(), usage: processUsage(pid) }));
  const last = first.map((reading) => ({ ...reading }));
  const sampler = pids.length
    ? setInterval(() => {
        pids.forEach((pid, index) => {
          const usage = processUsage(pid);
          const now = Date.now();
          const before = last[index];
          if (!usage || !before.usage) return;
          const wall = (now - before.at) / 1000;
          if (wall < MIN_WINDOW_SECONDS) return;
          perProcess[index].push({ cpuPercent: ((usage.cpuSeconds - before.usage.cpuSeconds) / wall) * 100, rssMiB: usage.rssMiB });
          last[index] = { at: now, usage };
        });
      }, 1000)
    : null;
  const startedAt = Date.now();
  // The streams are dealt out to the replicas in turn, as a Service would.
  const results = await Promise.all(Array.from({ length: streams }, (_, i) => openStream(urls[i % urls.length], agent)));
  if (sampler) clearInterval(sampler);
  const ended = pids.map((pid) => ({ at: Date.now(), usage: processUsage(pid) }));
  const allStats = await Promise.all(urls.map((url) => getJSON(url + "/__stats")));
  const stats = {
    peak_open_streams: sum(allStats, "peak_open_streams"),
    completed_streams: sum(allStats, "completed_streams"),
    aborted_streams: sum(allStats, "aborted_streams"),
  };

  const promised = tokensPerSecond;
  const rates = results.filter((r) => r.ok).map((r) => r.tokens / r.seconds);
  rates.sort((a, b) => a - b);
  const firsts = results.map((r) => r.firstTokenSeconds).filter((v) => v !== null).sort((a, b) => a - b);
  return {
    replicas: urls.length,
    streams,
    ended: results.filter((r) => r.ok).length,
    failed: results.filter((r) => !r.ok).length,
    wallSeconds: (Date.now() - startedAt) / 1000,
    promised: { tokensPerSecond: promised, turnSeconds },
    server: { peakOpenStreams: stats.peak_open_streams, completed: stats.completed_streams, aborted: stats.aborted_streams },
    streamRate: {
      minTokensPerSecond: round(rates[0] ?? 0),
      p5TokensPerSecond: round(percentile(rates, 5)),
      medianTokensPerSecond: round(percentile(rates, 50)),
      // The share of streams that got at least 90% of the promised rate.
      shareAtLeast90Percent: round(rates.filter((r) => r >= 0.9 * promised).length / Math.max(1, results.length)),
    },
    firstTokenSeconds: { p50: round(percentile(firsts, 50)), p95: round(percentile(firsts, 95)), max: round(firsts.at(-1) ?? 0) },
    // One entry per server process: the CPU averaged over the whole streaming
    // time, the busiest window of at least MIN_WINDOW_SECONDS, and the largest size.
    processes: perProcess.map((samples, index) => ({
      samples: samples.length,
      cpuPercentAverage: round(averageCpu(first[index], ended[index])),
      cpuPercentPeak: round(Math.max(0, ...samples.map((s) => s.cpuPercent))),
      rssMiBMax: round(Math.max(0, ...samples.map((s) => s.rssMiB))),
    })),
  };
}

/** CPU percent of one process between two readings (0 when either is missing). */
export function averageCpu(from, to) {
  if (!from?.usage || !to?.usage) return 0;
  const wall = (to.at - from.at) / 1000;
  return wall > 0 ? ((to.usage.cpuSeconds - from.usage.cpuSeconds) / wall) * 100 : 0;
}

function sum(list, key) {
  return list.reduce((total, item) => total + (item[key] ?? 0), 0);
}

function round(v) {
  return Math.round(v * 100) / 100;
}

function fetchReset(url) {
  return new Promise((resolve, reject) => {
    http.request(url + "/__stats", { method: "DELETE" }, (r) => (r.resume(), r.on("end", resolve))).on("error", reject).end();
  });
}

function parse(argv) {
  const o = { urls: [], streams: 1200, pids: [], out: "" };
  for (let i = 0; i < argv.length; i += 2) {
    const key = argv[i];
    const value = argv[i + 1];
    if (key === "--url") o.urls = value.split(",").map((u) => u.replace(/\/$/, ""));
    else if (key === "--streams") o.streams = Number(value);
    else if (key === "--pid") o.pids = value.split(",").map(Number);
    else if (key === "--out") o.out = value;
    else throw new Error(`unknown argument ${key}`);
  }
  if (o.urls.length === 0 || o.urls.some((u) => !u)) throw new Error("--url is required");
  if (o.pids.length > 0 && o.pids.length !== o.urls.length) throw new Error("--pid needs one pid per --url");
  if (!(o.streams > 0)) throw new Error("--streams must be a positive number");
  return o;
}

if (process.argv[1] === fileURLToPath(import.meta.url)) {
  const options = parse(process.argv.slice(2));
  // The promised rate and length are the mock's own; read them from the process
  // the check is told about, through the stats route's neighbour: the defaults.
  const tokensPerSecond = Number(process.env.MOCK_LLM_LOAD_TOKENS_PER_SECOND ?? 50);
  const turnSeconds = Number(process.env.MOCK_LLM_LOAD_TURN_SECONDS ?? 10);
  for (const url of options.urls) {
    if (!(await getJSON(url + "/__stats")).load_mode) {
      console.error("the mock at this address is not in load mode (MOCK_LLM_LOAD=1): nothing to check");
      process.exit(2);
    }
  }
  const report = await run({ ...options, tokensPerSecond, turnSeconds });
  const text = JSON.stringify(report, null, 2);
  console.log(text);
  if (options.out) writeFileSync(options.out, text + "\n");
  process.exit(report.failed === 0 ? 0 : 1);
}
