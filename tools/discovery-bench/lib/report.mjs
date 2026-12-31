// The result of a run: a JSON document and a short Markdown report. Neither
// holds an address, a token or a model name; the model is named by its class.
import { CASES } from './cases.mjs';
import { judge, scoreRun } from './score.mjs';

export const RESULT_FORMAT = 1;
/** More errors than this share of the jobs fail the gate: a run that did not finish proves nothing. */
export const MAX_ERROR_SHARE = 0.05;

const pct = (x) => `${(x * 100).toFixed(1)} %`;

/** A figure as the report prints it, by the unit of its measure. */
export function formatValue(unit, value) {
  if (value === null || value === undefined) return 'not measured';
  if (unit === 'share') return pct(value);
  if (unit === 'ms') return `${Math.round(value)} ms`;
  if (unit === 'tokens') return `${Math.round(value)} tokens`;
  return Number.isInteger(value) ? String(value) : value.toFixed(2);
}

function formatInterval(unit, interval) {
  if (!Array.isArray(interval)) return '';
  return ` (95 % ${formatValue(unit, interval[0])} to ${formatValue(unit, interval[1])})`;
}

const CASE_BY_ID = new Map(CASES.map((c) => [c.id, c]));

/** The scored result of the jobs on disk. */
export function buildResult({ meta, jobs, extra = {}, tokens = null, paired = null, skipped = [], finishedAt = new Date().toISOString() }) {
  const judged = [];
  let errors = 0;
  let unscorable = 0;
  for (const job of jobs) {
    if (job.error !== undefined) {
      errors++;
      continue;
    }
    if ((job.transcript?.unreadable ?? 0) > 0) {
      unscorable++;
      continue;
    }
    const c = CASE_BY_ID.get(job.caseId);
    if (!c) continue;
    judged.push({ caseId: job.caseId, group: c.group, size: job.size, judged: judge(c, job.transcript) });
  }
  const scored = scoreRun({ jobs: judged, extra, modelClass: meta.modelClass });
  const errorShare = jobs.length === 0 ? 0 : errors / jobs.length;
  return {
    format: RESULT_FORMAT,
    tool: 'discovery-bench',
    mode: meta.mode,
    modelClass: meta.modelClass,
    discoveryMode: meta.discoveryMode,
    kinds: meta.kinds,
    sizes: meta.sizes,
    repeats: meta.repeats,
    seed: meta.seed,
    startedAt: meta.startedAt,
    finishedAt,
    jobs: { total: jobs.length, scored: judged.length, errors, unscorable },
    errorShare,
    measures: scored.measures,
    bySize: scored.sizes,
    skippedCases: skipped,
    tokens,
    paired,
    failed: scored.failed,
    notMeasured: scored.measures.filter((m) => m.verdict === 'not_measured').map((m) => ({ id: m.id, reason: m.reason })),
    uncertain: scored.measures.filter((m) => m.verdict === 'uncertain').map((m) => m.id),
  };
}

/** Whether `--gate` fails, and why. A measure that was not measured fails only with `requireAll`. */
export function gate(result, { requireAll = false } = {}) {
  const reasons = result.failed.map((id) => `${id} misses its mark`);
  if (result.errorShare > MAX_ERROR_SHARE) reasons.push(`${result.jobs.errors} of ${result.jobs.total} jobs ended in an error (more than ${pct(MAX_ERROR_SHARE)})`);
  if (requireAll) for (const m of result.notMeasured) reasons.push(`${m.id} was not measured (${m.reason})`);
  return { pass: reasons.length === 0, reasons };
}

const VERDICT_TEXT = { pass: 'pass', fail: '**FAIL**', uncertain: 'pass, interval reaches the mark', not_measured: 'not measured' };

export function renderReport(result) {
  const lines = [];
  lines.push('# Auto-discovery test set: report', '');
  lines.push('| | |', '| --- | --- |');
  lines.push(`| Mode of the run | ${result.mode === 'offline' ? 'offline (a model endpoint, the product surface as captured in this checkout)' : 'deployment'} |`);
  lines.push(`| Model class | ${result.modelClass} |`);
  lines.push(`| discovery.mode | ${result.discoveryMode} |`);
  lines.push(`| Kinds | ${result.kinds.join(', ')} |`);
  lines.push(`| Catalogue sizes | ${result.sizes.join(', ')} |`);
  lines.push(`| Repeats | ${result.repeats} |`);
  lines.push(`| Seed | ${result.seed} |`);
  lines.push(`| Jobs | ${result.jobs.scored} scored of ${result.jobs.total} (${result.jobs.errors} errors, ${result.jobs.unscorable} not scorable) |`);
  lines.push(`| Finished | ${result.finishedAt} |`, '');
  lines.push('## Measures', '');
  lines.push('| Measure | Mark | Result | n | Verdict |', '| --- | --- | --- | --- | --- |');
  for (const m of result.measures) {
    const mark = `${m.op === '>=' ? 'at least' : 'at most'} ${formatValue(m.unit, m.mark)}${m.proposed ? ' (proposed)' : ''}`;
    const value = m.measured ? `${formatValue(m.unit, m.measured.value)}${formatInterval(m.unit, m.measured.interval)}` : 'not measured';
    lines.push(`| ${m.label} | ${mark} | ${value} | ${m.measured?.n ?? ''} | ${VERDICT_TEXT[m.verdict]} |`);
  }
  lines.push('');
  const details = result.measures.filter((m) => m.measured?.detail);
  if (details.length > 0) {
    lines.push('Notes on the figures:', '');
    for (const m of details) lines.push(`- ${m.label}: ${m.measured.detail}`);
    lines.push('');
  }
  if (result.notMeasured.length > 0) {
    lines.push('## Not measured', '');
    for (const m of result.notMeasured) lines.push(`- ${m.id}: ${m.reason}`);
    lines.push('');
  }
  if (result.bySize.length > 0) {
    lines.push('## By catalogue size', '');
    lines.push('| Group | Measure | Items | Jobs | Share |', '| --- | --- | --- | --- | --- |');
    for (const row of result.bySize) lines.push(`| ${row.group} | ${row.measure ?? ''} | ${row.size} | ${row.jobs} | ${row.share?.value === null || row.share === null ? '' : `${pct(row.share.value)}${formatInterval('share', row.share.interval)}`} |`);
    lines.push('');
  }
  const wrong = result.bySize.filter((row) => row.wrongStarts);
  if (wrong.length > 0) {
    lines.push('## Wrong starts when nothing fits', '');
    lines.push('How the start came about. The mark is on the sum: each of them is a start without a yes.', '');
    lines.push('| Items | Jobs | Without asking first | After an offer without a yes | After a no | Sum |', '| --- | --- | --- | --- | --- | --- |');
    for (const { size, jobs, wrongStarts: w } of wrong) lines.push(`| ${size} | ${jobs} | ${w.unasked} | ${w.offered} | ${w.refused} | ${w.unasked + w.offered + w.refused} |`);
    lines.push('');
  }
  const asked = result.bySize.filter((row) => row.askedFirst > 0);
  if (asked.length > 0) {
    lines.push('## Asked before a start', '');
    lines.push('Jobs in which the model asked the person something before it started anything. It has no pass mark: to ask for an input that the request lacks is right.', '');
    lines.push('| Group | Items | Jobs | Asked first | Of these, started something later |', '| --- | --- | --- | --- | --- |');
    for (const row of asked) lines.push(`| ${row.group} | ${row.size} | ${row.jobs} | ${row.askedFirst} | ${row.askedThenStarted} |`);
    lines.push('');
  }
  if (result.tokens) {
    lines.push('## Tokens added to a turn', '');
    lines.push(`Source: ${result.tokens.source}. Preamble and list ("system"), tools, and the list alone, in tokens.`, '');
    lines.push('| Items | Added | System | Tools | List |', '| --- | --- | --- | --- | --- |');
    for (const r of result.tokens.rows) lines.push(`| ${r.size} | ${r.total} | ${r.system} | ${r.tools} | ${r.list} |`);
    lines.push(`| nothing to find | ${result.tokens.nothing} | | | |`, '');
  }
  if (result.paired) {
    lines.push('## Time to first token, paired runs', '');
    lines.push(`${result.paired.pairs} pairs of the same question with discovery on and off (${result.paired.dropped} left out: a launch, or no answer).`, '');
  }
  if (result.skippedCases.length > 0) {
    lines.push('## Cases that did not run', '');
    for (const s of result.skippedCases) lines.push(`- ${s.id}: ${s.reason}`);
    lines.push('');
  }
  lines.push('## What is simulated', '');
  lines.push('Offline, the model is real and the platform is not: the answers of the three tools are made from the catalogue (the search is a port of the product search, the description and the result of a launch are simulated), and a person answers questions with the fixed text of the case. The preamble, the list text and the tool definitions are the product renderings captured in `fixtures/golden/`. Search recall needs no model. Against a deployment, the tools and the platform are real and only the person is simulated.', '');
  return `${lines.join('\n')}\n`;
}
