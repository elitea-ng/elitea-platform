// The Markdown report of one run, and of the comparison of two.
import { CRITERIA, byGroup, compare, mean, median, summarize, unavailable } from './stats.mjs';

const num = (v, digits = 0) => (v === null || v === undefined ? 'n/a' : v.toLocaleString('en-US', { maximumFractionDigits: digits, minimumFractionDigits: digits }));
const pct = (v, digits = 1) => (v === null || v === undefined ? 'n/a' : `${(v * 100).toFixed(digits)}%`);
const signed = (v, digits = 1) => (v === null || v === undefined ? 'n/a' : `${v >= 0 ? '+' : ''}${(v * 100).toFixed(digits)}%`);
const secs = (ms) => (ms === null || ms === undefined ? 'n/a' : `${(ms / 1000).toFixed(1)} s`);
const interval = (pair, fmt) => (pair === null || pair === undefined ? 'too few tasks for an interval' : `${fmt(pair[0])} to ${fmt(pair[1])}`);
const table = (head, rows) => [`| ${head.join(' | ')} |`, `|${head.map(() => ' --- ').join('|')}|`, ...rows.map((row) => `| ${row.join(' | ')} |`)].join('\n');

const GROUP_ORDER = ['data', 'builder', 'planner', 'approval', 'mcp', 'followup', 'plain'];
const orderOf = (groups) => [...GROUP_ORDER.filter((g) => groups.has(g)), ...[...groups.keys()].filter((g) => !GROUP_ORDER.includes(g)).sort()];

function metricRows(results) {
  const groups = byGroup(results);
  const rows = orderOf(groups).map((group) => [group, summarize(groups.get(group))]);
  rows.push(['all', summarize(results)]);
  return rows;
}

/** True when every job that reported cached tokens reported none: the server may not report them at all. */
export function cacheAllZero(results) {
  const known = results.filter((r) => r.usage?.available && r.usage.cacheReadTokens !== null && r.usage.cacheReadTokens !== undefined);
  return known.length > 0 && known.every((r) => r.usage.cacheReadTokens === 0);
}

function runTable(results) {
  const zero = cacheAllZero(results);
  return table(
    ['Group', 'Jobs', 'Solved', 'Prompt tokens per solved task', 'Cached share', 'Model calls', 'Total time (median)', 'First word (median)', 'Tool calls', 'Wrong tool', 'Failed tool calls', 'Of them invalid arguments'],
    metricRows(results).map(([group, s]) => [
      group,
      String(s.jobs),
      `${s.solved} (${pct(s.solvedRate)})`,
      s.promptTokensKnown === s.solved ? num(s.promptTokensPerSolved) : `${num(s.promptTokensPerSolved)} (${s.promptTokensKnown} of ${s.solved})`,
      s.cacheKnown === 0 ? 'n/a' : zero ? '0 (not reported?)' : pct(s.cacheShare),
      num(s.callsPerSolved, 1),
      secs(s.totalMsMedian),
      secs(s.firstWordMsMedian),
      s.toolsKnown === 0 ? 'n/a' : num(s.toolCalls, 1),
      s.toolsKnown === 0 ? 'n/a' : num(s.wrongToolCalls, 2),
      s.toolsKnown === 0 ? 'n/a' : num(s.failedToolCalls, 2),
      s.toolsKnown === 0 ? 'n/a' : num(s.invalidToolCalls, 2),
    ]),
  );
}

function unavailableSection(results) {
  const rows = unavailable(results);
  const errored = results.filter((r) => r.error !== undefined);
  const lines = ['## What the platform did not give', ''];
  if (cacheAllZero(results)) lines.push('Cached tokens were zero in every job. Either nothing was served from the cache, or the model server does not report cached tokens (an OpenAI-compatible server that sends no `prompt_tokens_details` reads as zero). Read the cached share as not measured unless the server is known to report it.', '');
  if (rows.length === 0) lines.push('Every figure of every job was available.');
  else {
    lines.push('A figure that is missing is left out of the averages above and is never estimated.', '', table(['Figure and reason', 'Jobs'], rows.map(([text, n]) => [text, String(n)])));
  }
  const failedRuns = results.filter((r) => r.turns?.some((turn) => turn.end === 'failed'));
  if (failedRuns.length > 0) lines.push('', `${failedRuns.length} jobs had a run that failed (the model service or the platform gave up). They count as not solved; run the command again with --retry-errors to run them again.`);
  if (errored.length > 0) {
    lines.push('', `${errored.length} jobs ended with an error before they could be judged. They count as not solved. First messages:`, '');
    for (const message of [...new Set(errored.map((r) => r.error))].slice(0, 5)) lines.push(`- ${message}`);
  }
  return lines.join('\n');
}

const LIMITS = `## What this report cannot tell

- "Wrong tool" is a tool call whose name is not in the task's list of tools that fit it. It needs the run's step records; when the token cannot read them the column says n/a.
- "Failed tool calls" counts the steps the platform marks as an error. It does so for a tool that signals its failure to the platform (a remote MCP tool that answers with an error flag), and not for a tool that reports a failure as ordinary text (the file toolkit does): that call reads as ok. "Of them invalid arguments" is a guess from the words of the tool's own message ("invalid arguments", "must be", "is required", ...); the platform keeps no cause.
- Time to the first word is measured by the benchmark at its own connection (from the send to the first text frame), so it includes the network between the two. Total time is measured the same way.
- Prompt tokens, cached tokens and model calls are what the gateway's request log recorded for the run (sub-agents included). Cached tokens are what the provider reported.
- A task counts as solved when every turn's automatic check passes. The checks read the final answer; they do not read what a tool did.
- The effect of prompt caching on cost is not measured here, only the share of prompt tokens the provider read from its cache.`;

/** One row per task: how many repeats were solved, and how far the repeats are from each other. */
function taskTable(results) {
  const tasks = new Map();
  for (const r of results) tasks.set(r.taskId, [...(tasks.get(r.taskId) ?? []), r]);
  const range = (values) => (values.length === 0 ? 'n/a' : values.length === 1 ? num(values[0]) : `${num(Math.min(...values))} to ${num(Math.max(...values))}`);
  const rows = [...tasks.entries()].map(([id, list]) => {
    const solved = list.filter((r) => r.solved);
    const prompt = solved.filter((r) => r.usage?.available).map((r) => r.usage.promptTokens);
    const times = solved.map((r) => r.totalMs).filter(Number.isFinite);
    return [id, list[0].group, `${solved.length} of ${list.length}`, prompt.length === 0 ? 'n/a' : num(mean(prompt)), range(prompt), times.length === 0 ? 'n/a' : secs(median(times)), range(times.map((ms) => Math.round(ms / 100) / 10))];
  });
  return table(['Task', 'Group', 'Solved', 'Prompt tokens per solved task', 'Prompt tokens, lowest to highest', 'Total time (median)', 'Seconds, shortest to longest'], rows);
}

export function runReport(meta, results) {
  const jobs = results.length;
  return [
    `# Tool surface benchmark: ${meta.label}`,
    '',
    `Started ${meta.startedAt}. ${jobs} jobs finished of ${meta.taskIds.length * meta.repeats} planned (${meta.taskIds.length} tasks, ${meta.repeats} repeats).${meta.note ? ` Note: ${meta.note}` : ''}`,
    '',
    '## Results',
    '',
    runTable(results),
    '',
    'Prompt tokens are averaged over the solved jobs only. Times are medians over the solved jobs.',
    '',
    '## Per task',
    '',
    taskTable(results),
    '',
    unavailableSection(results),
    '',
    LIMITS,
    '',
  ].join('\n');
}

const mark = (ok) => (ok === null ? 'not measurable' : ok ? 'met' : 'not met');

export function compareReport(metaA, resultsA, metaB, resultsB, options = {}) {
  const c = compare(resultsA, resultsB, options);
  const lines = [
    `# Tool surface benchmark: ${metaA.label} (A) against ${metaB.label} (B)`,
    '',
    `${c.compared} tasks have results on both sides and are compared task by task (${c.onlyInA} only in A, ${c.onlyInB} only in B are left out). Intervals are 95% by resampling the tasks.`,
    '',
    '## Criteria of the ADR',
    '',
    table(
      ['Criterion', 'Result', 'Interval', 'Verdict'],
      [
        [`Share of solved tasks is not lower by more than ${CRITERIA.solvedDrop * 100} points`, `${pct(c.solvedShareA)} to ${pct(c.solvedShareB)} (${signed(c.solvedDiff)} points)`, interval(c.solvedInterval, (v) => signed(v)), mark(c.verdict.solved)],
        [`Prompt tokens per solved task fall by at least ${CRITERIA.tokensFall * 100}%`, `${signed(c.tokenChange)} over ${c.tokenRows} tasks`, interval(c.tokenInterval, (v) => signed(v)), mark(c.verdict.tokens)],
        [`Plain questions are not slower (tolerance ${(options.timeTolerance ?? CRITERIA.timeTolerance) * 100}%)`, `${signed(c.timeChange)} over ${c.plainRows} tasks`, interval(c.timeInterval, (v) => signed(v)), mark(c.verdict.plainTime)],
      ],
    ),
    '',
    `Task by task, B solved a larger share in ${c.better}, a smaller one in ${c.worse} and the same in ${c.same}.`,
    '',
    '## Run A',
    '',
    runTable(resultsA),
    '',
    '## Run B',
    '',
    runTable(resultsB),
    '',
    '## Tasks that changed',
    '',
  ];
  const changed = c.tasks.filter((t) => t.a.solvedRate !== t.b.solvedRate);
  if (changed.length === 0) lines.push('No task changed its share of solved repeats.');
  else lines.push(table(['Task', 'Group', 'A solved', 'B solved'], changed.map((t) => [t.id, t.group, `${t.a.solved} of ${t.repeatsA}`, `${t.b.solved} of ${t.repeatsB}`])));
  lines.push('', '## What the platform did not give', '', '### Run A', '', unavailableSection(resultsA).split('\n').slice(2).join('\n'), '', '### Run B', '', unavailableSection(resultsB).split('\n').slice(2).join('\n'), '', LIMITS, '');
  return lines.join('\n');
}
