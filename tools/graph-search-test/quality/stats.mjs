// The statistics of the quality run (ADR-0055 Amendment 2, Q0.5): scores, the
// paired bootstrap, the pass marks. Pure functions over the rows the runner
// writes (results.jsonl); standard library only.

export const VARIANTS = ["A", "B", "C", "D"];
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
export function pairedSet(rows, test, needed = VARIANTS, read = points) {
  const out = [];
  for (const [id, variants] of byQuestion(rows)) {
    const any = Object.values(variants)[0];
    if (!test(any)) continue;
    const scores = {};
    let complete = true;
    for (const v of needed) {
      const s = variants[v] ? read(variants[v].verdict) : null;
      if (s === null) complete = false;
      scores[v] = s;
    }
    if (complete) out.push({ id, scores, row: any });
  }
  return out;
}

const pct = (x) => x * 100;

/** Mean points of each variant over a paired set, in percent. */
export function variantMeans(set) {
  return Object.fromEntries(VARIANTS.map((v) => [v, pct(mean(set.map((q) => q.scores[v])))]));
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
  const multi = pairedSet(rows, GROUPS[0][1], VARIANTS, read);
  const simple = pairedSet(rows, GROUPS[3][1], VARIANTS, read);
  const m = variantMeans(multi);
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
  const s = variantMeans(simple);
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
  const pairs = [["B", "A"], ["C", "A"], ["D", "A"], ["C", "B"], ["D", "B"], ["D", "C"]];
  return GROUPS.map(([name, test]) => {
    const set = pairedSet(rows, test, VARIANTS, read);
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
  return GROUPS.map(([name, test]) => ({
    group: name,
    recall: Object.fromEntries(
      VARIANTS.map((v) => {
        const xs = rows.filter((r) => r.variant === v && test(r) && typeof r[field] === "number").map((r) => r[field]);
        return [v, pct(mean(xs))];
      }),
    ),
  }));
}

/** Search time (microseconds in the rows) as milliseconds: p50, p95 and mean per variant. */
export function searchTime(rows) {
  return Object.fromEntries(
    VARIANTS.map((v) => {
      const xs = rows.filter((r) => r.variant === v && typeof r.search_us === "number").map((r) => r.search_us / 1000);
      return [v, { n: xs.length, p50: quantile(xs, 0.5), p95: quantile(xs, 0.95), mean: mean(xs) }];
    }),
  );
}

/** Tokens and model calls per question and variant (answer, judge and, for B, the split). */
export function costTable(rows) {
  return Object.fromEntries(
    VARIANTS.map((v) => {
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
