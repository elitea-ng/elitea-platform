// The statistics of the quality run (ADR-0055 Amendment 2, Q0.5): scores, the
// paired bootstrap, the pass marks. Pure functions over the rows the runner
// writes (results.jsonl); standard library only.

// A to E are searches; F is a model that searches by itself (extra information, not a pass mark).
export const VARIANTS = ["A", "B", "C", "D", "E", "F"];
// The four variants of the pass marks.
export const PRODUCT = ["A", "B", "C", "D"];

/** The variants that have rows, in order. */
export function variantsIn(rows) {
  return VARIANTS.filter((v) => rows.some((r) => r.variant === v));
}
export const POINTS = { correct: 1, partly: 0.5, wrong: 0 };

/** Points of a verdict: correct 1, partly 0.5, wrong 0. `null` when the judge gave none. */
export function points(verdict) {
  return Object.hasOwn(POINTS, verdict) ? POINTS[verdict] : null;
}

/** The strict reading: only `correct` counts. */
export function strictPoints(verdict) {
  return points(verdict) === null ? null : verdict === "correct" ? 1 : 0;
}

/** A small seeded generator (mulberry32), so a bootstrap repeats exactly. */
export function rng(seed) {
  let a = seed >>> 0;
  return () => {
    a = (a + 0x6d2b79f5) >>> 0;
    let t = a;
    t = Math.imul(t ^ (t >>> 15), t | 1);
    t ^= t + Math.imul(t ^ (t >>> 7), t | 61);
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}

export const mean = (xs) => (xs.length === 0 ? NaN : xs.reduce((s, x) => s + x, 0) / xs.length);

/** The q-quantile (0..1) by linear interpolation of a sorted copy. */
export function quantile(xs, q) {
  if (xs.length === 0) return NaN;
  const s = [...xs].sort((a, b) => a - b);
  const pos = (s.length - 1) * q;
  const lo = Math.floor(pos);
  const hi = Math.ceil(pos);
  return s[lo] + (s[hi] - s[lo]) * (pos - lo);
}

/**
 * Paired bootstrap of the mean of `diffs` (one difference per question, in points of 100):
 * `resamples` resamples of the questions with replacement; the interval is the 2.5% and 97.5% percentile.
 */
export function pairedBootstrap(diffs, { seed = 1, resamples = 10000 } = {}) {
  const n = diffs.length;
  if (n === 0) return { n, mean: NaN, lo: NaN, hi: NaN };
  const next = rng(seed);
  const means = new Array(resamples);
  for (let r = 0; r < resamples; r += 1) {
    let sum = 0;
    for (let i = 0; i < n; i += 1) sum += diffs[Math.floor(next() * n)];
    means[r] = sum / n;
  }
  return { n, mean: mean(diffs), lo: quantile(means, 0.025), hi: quantile(means, 0.975) };
}

/**
 * The score of one cell (a question and a variant). A cell merged from repeats holds the verdicts of
 * all of them in `repeats`: its score is their mean, and it has none when one repeat had no verdict.
 */
export function cell(row, read = points) {
  if (!row) return null;
  if (Array.isArray(row.repeats)) {
    const xs = row.repeats.map((v) => read(v));
    return xs.every((x) => x !== null) ? mean(xs) : null;
  }
  return read(row.verdict);
}

/** `{id -> {A: row, B: row, ...}}` */
export function byQuestion(rows) {
  const out = new Map();
  for (const row of rows) {
    if (!out.has(row.id)) out.set(row.id, {});
    out.get(row.id)[row.variant] = row;
  }
  return out;
}

/** The groups of the report: a name and the test a question must pass. */
export const GROUPS = [
  ["multi", (r) => r.kind === "multi"],
  ["multi, platform documents", (r) => r.kind === "multi" && r.source === "platform-docs"],
  ["multi, benchmark", (r) => r.kind === "multi" && r.source === "benchmark"],
  ["simple", (r) => r.kind === "simple"],
];

/**
 * The questions of a group that every variant of `needed` has a verdict for (a question with a
 * missing verdict is left out of every comparison of the group, so the pairs stay pairs).
 */
export function pairedSet(rows, test, needed = variantsIn(rows), read = points) {
  const out = [];
  for (const [id, variants] of byQuestion(rows)) {
    const any = Object.values(variants)[0];
    if (!test(any)) continue;
    const scores = {};
    let complete = true;
    for (const v of needed) {
      const s = cell(variants[v], read);
      if (s === null) complete = false;
      scores[v] = s;
    }
    if (complete) out.push({ id, scores, row: any });
  }
  return out;
}

const pct = (x) => x * 100;

/** Mean points of each variant over a paired set, in percent. */
export function variantMeans(set, names = Object.keys(set[0]?.scores ?? {}).length > 0 ? Object.keys(set[0].scores) : VARIANTS) {
  return Object.fromEntries(names.map((v) => [v, pct(mean(set.map((q) => q.scores[v])))]));
}

/** One paired difference `left - right` over the set, in points of 100, with its bootstrap interval. */
export function difference(set, left, right, options) {
  const diffs = set.map((q) => pct(q.scores[left] - q.scores[right]));
  return pairedBootstrap(diffs, options);
}

/**
 * The pass marks over the rows.
 *
 * multi: the better of A and B is the one with the higher mean over the group's questions; C or D must
 * be at least 10 points above it, with the 95% interval of the paired difference above zero.
 * simple: C and D must be at most 2 points below A (the lower end of nothing is asked, only the mean).
 */
export function passMarks(rows, { read = points, ...options } = {}) {
  const result = {};
  const multi = pairedSet(rows, GROUPS[0][1], PRODUCT, read);
  const simple = pairedSet(rows, GROUPS[3][1], PRODUCT, read);
  const m = variantMeans(multi, PRODUCT);
  const better = m.A >= m.B ? "A" : "B";
  const against = {};
  for (const v of ["C", "D"]) {
    const d = difference(multi, v, better, options);
    against[v] = { ...d, pass: d.mean >= 10 && d.lo > 0 };
  }
  result.multi = {
    questions: multi.length,
    means: m,
    better_of_a_and_b: better,
    against,
    pass: against.C.pass || against.D.pass,
    winner: against.C.pass && against.D.pass ? "C and D" : against.C.pass ? "C" : against.D.pass ? "D" : null,
  };
  const s = variantMeans(simple, PRODUCT);
  const simpleAgainst = {};
  for (const v of ["C", "D"]) {
    const d = difference(simple, v, "A", options);
    simpleAgainst[v] = { ...d, pass: d.mean >= -2 };
  }
  result.simple = {
    questions: simple.length,
    means: s,
    against_a: simpleAgainst,
    pass: Object.fromEntries(["C", "D"].map((v) => [v, simpleAgainst[v].pass])),
  };
  return result;
}

/** Every pairwise difference of the report, per group. */
export function comparisons(rows, { read = points, ...options } = {}) {
  const here = variantsIn(rows);
  const pairs = [["B", "A"], ["C", "A"], ["D", "A"], ["C", "B"], ["D", "B"], ["D", "C"], ["E", "A"], ["E", "B"], ["E", "C"], ["E", "D"], ["F", "A"], ["F", "B"], ["F", "C"], ["F", "D"], ["F", "E"]].filter(
    ([l, r]) => here.includes(l) && here.includes(r),
  );
  return GROUPS.map(([name, test]) => {
    const set = pairedSet(rows, test, here, read);
    return {
      group: name,
      questions: set.length,
      means: variantMeans(set),
      differences: Object.fromEntries(pairs.map(([l, r]) => [`${l}-${r}`, difference(set, l, r, options)])),
    };
  });
}

/** Mean retrieval recall of the supporting documents per variant and group, in percent. */
export function recallTable(rows, field = "recall_context") {
  const here = variantsIn(rows);
  return GROUPS.map(([name, test]) => ({
    group: name,
    recall: Object.fromEntries(
      here.map((v) => {
        const xs = rows.filter((r) => r.variant === v && test(r) && typeof r[field] === "number").map((r) => r[field]);
        return [v, pct(mean(xs))];
      }),
    ),
  }));
}

/** Search time (microseconds in the rows) as milliseconds: p50, p95 and mean per variant. */
export function searchTime(rows) {
  return Object.fromEntries(
    variantsIn(rows).map((v) => {
      const xs = rows.filter((r) => r.variant === v && typeof r.search_us === "number").map((r) => r.search_us / 1000);
      return [v, { n: xs.length, p50: quantile(xs, 0.5), p95: quantile(xs, 0.95), mean: mean(xs) }];
    }),
  );
}

/** Tokens and model calls per question and variant (answer, judge and, for B, the split). */
export function costTable(rows) {
  return Object.fromEntries(
    variantsIn(rows).map((v) => {
      const mine = rows.filter((r) => r.variant === v);
      const sum = (f) => mean(mine.map(f));
      return [
        v,
        {
          n: mine.length,
          calls: sum((r) => r.calls ?? 0),
          prompt_tokens: sum((r) => r.prompt_tokens ?? 0),
          completion_tokens: sum((r) => r.completion_tokens ?? 0),
          reasoning_tokens: sum((r) => r.reasoning_tokens ?? 0),
          seconds: sum((r) => r.model_seconds ?? 0),
        },
      ];
    }),
  );
}

/**
 * Rows of several repeats of one run (same questions, other sampling seeds) as one set of rows: a
 * cell keeps the verdicts of all its repeats in `repeats` and the rows themselves in `rowsByRepeat`;
 * the costs are their means. One run gives its rows as they are.
 */
export function mergeRepeats(runs) {
  if (runs.length === 1) return runs[0];
  const cells = new Map();
  for (const rows of runs) {
    for (const r of rows) {
      const key = `${r.id}|${r.variant}`;
      if (!cells.has(key)) cells.set(key, { ...r, repeats: [], rowsByRepeat: [] });
      const c = cells.get(key);
      c.repeats.push(r.verdict);
      c.rowsByRepeat.push(r);
    }
  }
  const costs = ["calls", "prompt_tokens", "completion_tokens", "reasoning_tokens", "model_seconds", "searches"];
  return [...cells.values()].map((c) => {
    const out = { ...c };
    for (const f of costs) out[f] = mean(c.rowsByRepeat.map((r) => r[f] ?? 0));
    return out;
  });
}

/**
 * Recall at the level of the chunk: the share of the supporting quotes a chunk of the prompt (or of
 * the returned chunks) holds, over the questions that have a quote some chunk of its document holds.
 * Percent, per group and variant.
 */
export function chunkRecallTable(rows, field = "chunk_recall_context") {
  return GROUPS.map(([name, test]) => ({
    group: name,
    recall: Object.fromEntries(
      variantsIn(rows).map((v) => {
        const xs = rows.filter((r) => r.variant === v && test(r) && typeof r[field] === "number").map((r) => r[field]);
        return [v, pct(mean(xs))];
      }),
    ),
  }));
}

/** How many supporting quotes can be judged at the level of the chunk (rows of the first variant). */
export function judgeableTable(rows) {
  const first = variantsIn(rows)[0];
  return GROUPS.map(([name, test]) => {
    const mine = rows.filter((r) => r.variant === first && test(r));
    return {
      group: name,
      questions: mine.length,
      supports: mine.reduce((s, r) => s + (r.supporting?.length ?? 0), 0),
      judgeable_supports: mine.reduce((s, r) => s + (r.supports_judgeable ?? 0), 0),
      questions_with_a_judgeable_support: mine.filter((r) => (r.supports_judgeable ?? 0) > 0).length,
    };
  });
}

const accuracy = (cells, read = points) => {
  const xs = cells.map((r) => cell(r, read)).filter((x) => x !== null);
  return xs.length === 0 ? NaN : pct(mean(xs));
};

/**
 * Why a variant loses on the questions of a group although its document recall is high. Per
 * variant, over the cells that can be judged at the chunk level: where the supporting chunk was
 * (in the prompt; returned but not in the prompt, so cut by the token budget; not returned), the
 * median rank of the supporting chunk among the returned ones, the median number of chunks that
 * fitted the prompt, and the accuracy (points, percent) when the chunk was in the prompt and when it was not.
 */
export function chunkDiagnosis(rows, test = GROUPS[3][1]) {
  return Object.fromEntries(
    variantsIn(rows).map((v) => {
      const mine = rows.filter((r) => r.variant === v && test(r) && (r.supports_judgeable ?? 0) > 0);
      const inCtx = mine.filter((r) => r.supports_in_context === r.supports_judgeable);
      const cut = mine.filter((r) => r.supports_in_context < r.supports_judgeable && r.supports_in_returned === r.supports_judgeable);
      const missing = mine.filter((r) => r.supports_in_returned < r.supports_judgeable);
      const ranks = mine.flatMap((r) => (r.support_ranks ?? []).filter((x) => x !== null));
      return [
        v,
        {
          cells: mine.length,
          in_prompt: inCtx.length,
          returned_but_cut: cut.length,
          not_returned: missing.length,
          median_support_rank: quantile(ranks, 0.5),
          median_chunks_in_prompt: quantile(mine.map((r) => r.context_chunks ?? 0), 0.5),
          median_chunks_returned: quantile(mine.map((r) => r.returned_chunks ?? 0), 0.5),
          points_when_in_prompt: accuracy(inCtx),
          points_when_not_in_prompt: accuracy(mine.filter((r) => !inCtx.includes(r))),
        },
      ];
    }),
  );
}

/**
 * The spread of repeated runs. `runs` are the rows of each repeat. Per group and variant: the mean
 * points of each repeat, their lowest, highest and standard deviation; and over all cells the share
 * whose verdict was not the same in every repeat. Also each repeat's own result for the pass marks.
 */
export function spread(runs, read = points, options = { seed: 1, resamples: 2000 }) {
  const here = variantsIn(runs[0]);
  const groups = GROUPS.map(([name, test]) => {
    const perRepeat = runs.map((rows) => {
      const set = pairedSet(rows, test, here, read);
      return variantMeans(set, here);
    });
    return {
      group: name,
      variants: Object.fromEntries(
        here.map((v) => {
          const xs = perRepeat.map((m) => m[v]);
          const m = mean(xs);
          const sd = xs.length > 1 ? Math.sqrt(xs.reduce((s, x) => s + (x - m) ** 2, 0) / (xs.length - 1)) : NaN;
          return [v, { repeats: xs, mean: m, lowest: Math.min(...xs), highest: Math.max(...xs), sd }];
        }),
      ),
    };
  });
  const merged = mergeRepeats(runs);
  const cells = merged.filter((c) => Array.isArray(c.repeats));
  const flips = Object.fromEntries(
    here.map((v) => {
      const mine = cells.filter((c) => c.variant === v);
      const differing = mine.filter((c) => new Set(c.repeats).size > 1).length;
      return [v, { cells: mine.length, differing, share: mine.length === 0 ? NaN : pct(differing / mine.length) }];
    }),
  );
  const marks = runs.map((rows) => passMarks(rows, { ...options, read }));
  return {
    repeats: runs.length,
    groups,
    verdict_flips: flips,
    pass_marks_per_repeat: marks.map((m) => ({ multi: m.multi.pass, simple: m.simple.pass })),
  };
}

/**
 * Whether the best variant also beats F. "Best" is the variant of the group with the highest mean
 * points (once among the variants A to E, once among the graph variants C, D, E). "Beats" is a mean
 * difference above zero with the 95% interval above zero. For the groups multi and simple.
 */
export function againstAgent(rows, { read = points, ...options } = {}) {
  const here = variantsIn(rows);
  if (!here.includes("F")) return null;
  const out = {};
  for (const [name, test] of [GROUPS[0], GROUPS[3]]) {
    const set = pairedSet(rows, test, here, read);
    const means = variantMeans(set, here);
    const best = (names) => names.filter((v) => here.includes(v)).reduce((a, b) => (means[b] > means[a] ? b : a));
    const result = {};
    for (const [label, names] of [["best_of_a_to_e", ["A", "B", "C", "D", "E"]], ["best_of_graph", ["C", "D", "E"]]]) {
      const variant = best(names);
      const d = difference(set, variant, "F", options);
      result[label] = { variant, ...d, beats: d.mean > 0 && d.lo > 0 };
    }
    out[name] = { questions: set.length, means, ...result };
  }
  return out;
}

/** What F did: searches made per question, calls and how often it searched not at all. */
export function agentActivity(rows) {
  const mine = rows.filter((r) => r.variant === "F");
  if (mine.length === 0) return null;
  const searches = mine.map((r) => r.searches ?? 0);
  return {
    answers: mine.length,
    mean_searches: mean(searches),
    no_search: mine.filter((r) => (r.searches ?? 0) === 0).length,
    used_all_searches: mine.filter((r) => (r.searches ?? 0) >= 5).length,
    mean_calls: mean(mine.map((r) => r.calls ?? 0)),
  };
}

/**
 * The guard of F: F counts as measured only when at least half of its answers made a search (in
 * every repeat given). Otherwise the run says "F not measured" and gives no score for F.
 */
export function agentMeasured(rows, repeats = null) {
  const sets = repeats && repeats.length > 0 ? repeats : [rows];
  const checks = sets.map(agentActivity).filter((a) => a !== null);
  if (checks.length === 0) return null;
  const worst = Math.min(...checks.map((a) => (a.answers - a.no_search) / a.answers));
  return { measured: worst >= 0.5, share_with_search: worst };
}
