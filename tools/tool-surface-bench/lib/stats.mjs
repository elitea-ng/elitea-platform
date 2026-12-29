// Numbers of a run, and the paired comparison of two runs. A figure the
// platform did not give for a job is left out of its average and counted in
// `missing`: it is never replaced by a guess.

export const mean = (values) => (values.length === 0 ? null : values.reduce((a, b) => a + b, 0) / values.length);

export function median(values) {
  if (values.length === 0) return null;
  const sorted = [...values].sort((a, b) => a - b);
  const mid = sorted.length >> 1;
  return sorted.length % 2 === 1 ? sorted[mid] : (sorted[mid - 1] + sorted[mid]) / 2;
}

const finite = (values) => values.filter((v) => Number.isFinite(v));

/** What a set of jobs (one group, one task, or all) adds up to. */
export function summarize(results) {
  const solved = results.filter((r) => r.solved);
  const withUsage = solved.filter((r) => r.usage?.available);
  const cacheKnown = withUsage.filter((r) => r.usage.cacheReadTokens !== null && r.usage.cacheReadTokens !== undefined);
  const withTools = results.filter((r) => r.tools?.available);
  const prompt = withUsage.map((r) => r.usage.promptTokens);
  const cachedTokens = cacheKnown.reduce((a, r) => a + r.usage.cacheReadTokens, 0);
  const cacheBase = cacheKnown.reduce((a, r) => a + r.usage.promptTokens, 0);
  return {
    jobs: results.length,
    errored: results.filter((r) => r.error !== undefined).length,
    solved: solved.length,
    solvedRate: results.length === 0 ? null : solved.length / results.length,
    promptTokensPerSolved: mean(prompt),
    promptTokensKnown: prompt.length,
    cacheShare: cacheBase === 0 ? null : cachedTokens / cacheBase,
    cacheKnown: cacheKnown.length,
    callsPerSolved: mean(withUsage.map((r) => r.usage.llmCalls)),
    totalMsMedian: median(finite(solved.map((r) => r.totalMs))),
    firstWordMsMedian: median(finite(solved.map((r) => r.firstWordMs))),
    toolCalls: mean(withTools.map((r) => r.tools.calls)),
    wrongToolCalls: mean(withTools.map((r) => r.tools.wrong)),
    failedToolCalls: mean(withTools.map((r) => r.tools.failed)),
    invalidToolCalls: mean(withTools.map((r) => r.tools.invalid ?? 0)),
    toolsKnown: withTools.length,
    missing: {
      usage: solved.length - withUsage.length,
      cache: withUsage.length - cacheKnown.length,
      tools: results.length - withTools.length,
    },
  };
}

export function byGroup(results) {
  const groups = new Map();
  for (const r of results) groups.set(r.group, [...(groups.get(r.group) ?? []), r]);
  return groups;
}

/** The reasons figures were not available, with how many jobs each touched. */
export function unavailable(results) {
  const reasons = new Map();
  const note = (kind, reason) => reasons.set(`${kind}: ${reason}`, (reasons.get(`${kind}: ${reason}`) ?? 0) + 1);
  for (const r of results) {
    if (r.usage && !r.usage.available) note('tokens and calls', r.usage.reason ?? 'no reason given');
    if (r.tools && !r.tools.available) note('tool calls', r.tools.reason ?? 'no reason given');
    for (const turn of r.turns ?? []) if (turn.usage?.available && turn.usage.cacheReadTokens === null) note('cached tokens', 'the platform did not record them for the run');
  }
  return [...reasons.entries()].sort((a, b) => b[1] - a[1]);
}

/** A small seeded generator, so a report is the same every time it is made. */
function generator(seed) {
  let state = seed >>> 0;
  return () => {
    state = (state + 0x6d2b79f5) >>> 0;
    let t = state;
    t = Math.imul(t ^ (t >>> 15), t | 1);
    t ^= t + Math.imul(t ^ (t >>> 7), t | 61);
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}

/** The 95 % interval of `statistic` over `items`, by resampling the items (the tasks). */
export function bootstrap(items, statistic, { rounds = 2000, seed = 20261227 } = {}) {
  if (items.length < 2) return null;
  const random = generator(seed);
  const values = [];
  for (let round = 0; round < rounds; round++) {
    const sample = Array.from({ length: items.length }, () => items[Math.floor(random() * items.length)]);
    const value = statistic(sample);
    if (Number.isFinite(value)) values.push(value);
  }
  if (values.length < rounds / 2) return null;
  values.sort((a, b) => a - b);
  return [values[Math.floor(values.length * 0.025)], values[Math.ceil(values.length * 0.975) - 1]];
}

const byTask = (results) => {
  const tasks = new Map();
  for (const r of results) tasks.set(r.taskId, [...(tasks.get(r.taskId) ?? []), r]);
  return tasks;
};

/** The criteria of the ADR (Benchmark): points of solved share, share of prompt tokens, and a time. */
export const CRITERIA = { solvedDrop: 0.03, tokensFall: 0.4, timeTolerance: 0.05 };

/**
 * Compare run A (the reference) with run B task by task. Only the tasks both
 * runs have a result for are compared, and each task counts once however many
 * repeats it has.
 */
export function compare(resultsA, resultsB, { timeTolerance = CRITERIA.timeTolerance } = {}) {
  const a = byTask(resultsA);
  const b = byTask(resultsB);
  const shared = [...a.keys()].filter((id) => b.has(id)).sort();
  const rows = shared.map((id) => {
    const sa = summarize(a.get(id));
    const sb = summarize(b.get(id));
    return { id, group: a.get(id)[0].group, a: sa, b: sb, repeatsA: sa.jobs, repeatsB: sb.jobs };
  });
  const solved = rows.map((r) => r.b.solvedRate - r.a.solvedRate);
  const solvedStat = (items) => mean(items.map((r) => r.b.solvedRate - r.a.solvedRate));
  const tokenRows = rows.filter((r) => r.a.promptTokensPerSolved !== null && r.b.promptTokensPerSolved !== null);
  const tokenStat = (items) => mean(items.map((r) => r.b.promptTokensPerSolved)) / mean(items.map((r) => r.a.promptTokensPerSolved)) - 1;
  const plainRows = rows.filter((r) => r.group === 'plain' && r.a.totalMsMedian !== null && r.b.totalMsMedian !== null);
  const timeStat = (items) => mean(items.map((r) => r.b.totalMsMedian)) / mean(items.map((r) => r.a.totalMsMedian)) - 1;
  const solvedDiff = rows.length === 0 ? null : solvedStat(rows);
  const tokenChange = tokenRows.length === 0 ? null : tokenStat(tokenRows);
  const timeChange = plainRows.length === 0 ? null : timeStat(plainRows);
  return {
    tasks: rows,
    compared: rows.length,
    onlyInA: [...a.keys()].filter((id) => !b.has(id)).length,
    onlyInB: [...b.keys()].filter((id) => !a.has(id)).length,
    better: solved.filter((d) => d > 0).length,
    worse: solved.filter((d) => d < 0).length,
    same: solved.filter((d) => d === 0).length,
    solvedShareA: mean(rows.map((r) => r.a.solvedRate)),
    solvedShareB: mean(rows.map((r) => r.b.solvedRate)),
    solvedDiff,
    solvedInterval: bootstrap(rows, solvedStat),
    tokenRows: tokenRows.length,
    tokenChange,
    tokenInterval: bootstrap(tokenRows, tokenStat),
    plainRows: plainRows.length,
    timeChange,
    timeInterval: bootstrap(plainRows, timeStat),
    verdict: {
      solved: solvedDiff === null ? null : solvedDiff >= -CRITERIA.solvedDrop,
      tokens: tokenChange === null ? null : tokenChange <= -CRITERIA.tokensFall,
      plainTime: timeChange === null ? null : timeChange <= timeTolerance,
    },
  };
}
