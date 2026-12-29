// Runs the tasks against a deployment through its public API: one conversation
// per task and repeat, a message per turn, the answer checked by the task's own
// check, and the figures the platform recorded for each run read back. Nothing
// is estimated: a figure the platform does not give is recorded as unavailable
// with the reason.
import { randomUUID } from 'node:crypto';
import { readFileSync } from 'node:fs';
import { join } from 'node:path';
import { ApiError } from './api.mjs';
import { evaluate } from './checks.mjs';
import { newFold, readStream } from './sse.mjs';
import { jobKey } from './store.mjs';
import { withVariables } from './tasks.mjs';

/** Tools that are no choice of a task: memory, and the two tools of tools on demand (their calls are counted by name in the results). */
export const NEUTRAL_TOOLS = ['remember', 'recall', 'forget', 'read_tools', 'call_tool'];

export const DEFAULT_PARALLEL = 4;
export const MAX_PARALLEL = 8;
export const DEFAULT_REPEATS = 5;

export function parallelism(value) {
  const n = value === undefined ? DEFAULT_PARALLEL : Number(value);
  if (!Number.isInteger(n) || n < 1 || n > MAX_PARALLEL) throw new Error(`--parallel must be a whole number from 1 to ${MAX_PARALLEL}`);
  return n;
}

const sleep = (ms, signal) =>
  new Promise((resolve) => {
    const timer = setTimeout(resolve, ms);
    signal?.addEventListener(
      'abort',
      () => {
        clearTimeout(timer);
        resolve();
      },
      { once: true },
    );
  });

const refused = (error) => error instanceof ApiError && [403, 404, 501].includes(error.status);

/**
 * The platform marks a tool call that failed with `status: "error"` and the tool's own message in
 * `error` in the step's summary (checked on a remote MCP tool that answers `isError`). A tool that
 * reports its failure as ordinary text (the file toolkit does) is marked ok, and nothing here can
 * tell. A failure whose message names the arguments is counted again as "invalid arguments".
 */
const INVALID_ARGUMENTS = /invalid (argument|param|input)|must (be|look|have|match)|is required|missing (required )?(argument|param|field|key)|unknown (argument|param|field)|schema|not a valid|cannot be parsed|expected (a|an|one of)/i;
const invalidArguments = (step) => INVALID_ARGUMENTS.test(String(step.summary?.error ?? ''));

const stepFailed = (step) => {
  const summary = step.summary ?? {};
  return (summary.error !== undefined && summary.error !== null && summary.error !== false) || summary.is_error === true || ['error', 'failed'].includes(summary.status) || ['error', 'failed'].includes(summary.outcome);
};

/** What one read of the analytics of a run says: figures, "the platform has none", or "not there yet". */
async function readAnalytics(ctx, executionId) {
  try {
    const body = await ctx.client.executionAnalytics(ctx.projectId, executionId, ctx.signal);
    if (body.available === false) return { final: { available: false, reason: `the platform has no figures for this run (${body.unavailable_reason ?? 'no reason given'})` } };
    const totals = body.totals ?? {};
    if ((totals.llm_calls ?? 0) === 0) return { pending: true };
    return {
      figures: {
        available: true,
        llmCalls: totals.llm_calls,
        promptTokens: totals.prompt_tokens ?? 0,
        completionTokens: totals.completion_tokens ?? 0,
        // Absent for a call logged before the platform recorded it: unknown, not zero.
        cacheReadTokens: Number.isFinite(totals.cache_read_tokens) ? totals.cache_read_tokens : null,
        avgCallMs: Number.isFinite(totals.avg_duration_ms) ? totals.avg_duration_ms : null,
      },
    };
  } catch (error) {
    if (ctx.signal?.aborted) throw error;
    if (refused(error)) return { final: { available: false, reason: `the platform refused the analytics of the run (${error.status})` } };
    return { pending: true };
  }
}

/** The same for the steps of a run: its tool calls, and how many model calls it holds. */
async function readSteps(ctx, executionId, allowed) {
  try {
    const steps = await ctx.client.runSteps(ctx.projectId, executionId, ctx.signal);
    if (steps.length === 0) return { pending: true };
    const calls = {};
    let failed = 0;
    let invalid = 0;
    for (const step of steps) {
      if (step.kind !== 'tool_call') continue;
      calls[step.name] = (calls[step.name] ?? 0) + 1;
      if (stepFailed(step)) {
        failed++;
        if (invalidArguments(step)) invalid++;
      }
    }
    const total = Object.values(calls).reduce((a, b) => a + b, 0);
    const wrong = Object.entries(calls).filter(([name]) => !allowed.has(name)).reduce((sum, [, n]) => sum + n, 0);
    return { figures: { available: true, calls, total, failed, invalid, wrong, modelCalls: steps.filter((step) => step.kind === 'model_call').length, approvals: steps.filter((step) => step.kind === 'approval').length } };
  } catch (error) {
    if (ctx.signal?.aborted) throw error;
    // A 404 on a finished run means its steps are not written yet; 403 is final.
    if (error instanceof ApiError && error.status === 404) return { pending: true };
    return { final: { available: false, reason: refused(error) ? `the token cannot read run steps (${error.status}); it needs the permission to read run evidence` : `the run steps could not be read (${error.message})` } };
  }
}

/**
 * The platform's record of one turn: tokens, cached tokens and model calls from
 * the request log, tool calls from the run's steps. Both are written a moment
 * after the answer, so the read waits until the two agree on the number of model
 * calls and until a second read gives the same figures.
 */
async function readRecorded(ctx, executionId, allowed) {
  const deadline = performance.now() + ctx.options.usageWaitMs;
  let previous = '';
  for (;;) {
    const [usage, tools] = await Promise.all([readAnalytics(ctx, executionId), readSteps(ctx, executionId, allowed)]);
    const stepsDone = tools.final !== undefined || tools.figures !== undefined;
    const usageDone = usage.final !== undefined || usage.figures !== undefined;
    const agree = usage.figures === undefined || tools.figures === undefined || tools.figures.modelCalls === usage.figures.llmCalls;
    const snapshot = JSON.stringify([usage.figures?.llmCalls, usage.figures?.promptTokens, tools.figures?.total, tools.figures?.modelCalls]);
    const settled = stepsDone && usageDone && agree && snapshot === previous;
    const finalAnswer = usage.final !== undefined && tools.final !== undefined;
    if (settled || finalAnswer || performance.now() >= deadline) {
      const seconds = ctx.options.usageWaitMs / 1000;
      const tooLate = (what) => ({ available: false, reason: `${what} after ${seconds < 1 ? seconds.toFixed(1) : Math.round(seconds)} s` });
      return {
        usage: usage.figures ?? usage.final ?? tooLate('the request log held no model call of this run'),
        tools: tools.figures ?? tools.final ?? tooLate('the step record held no step of this run'),
        // The two records did not settle in time: the figures are what was there.
        unsettled: !settled && !finalAnswer && (usage.figures !== undefined || tools.figures !== undefined),
      };
    }
    previous = snapshot;
    await sleep(ctx.options.usagePollMs, ctx.signal);
  }
}

/** Follow a turn to its end on the event stream; when the stream is lost, on the transcript. */
async function follow(ctx, started, turnSignal) {
  const { client, projectId, conversation, options } = ctx;
  const fold = newFold();
  let cursor = null;
  for (let losses = 0; fold.end === null && losses < 3 && !turnSignal.aborted; losses++) {
    try {
      const response = await client.openEvents(started.eventsUrl, { cursor, signal: turnSignal });
      cursor = (await readStream(response, { signal: turnSignal, fold })).cursor ?? cursor;
    } catch (error) {
      if (turnSignal.aborted) break;
      if (refused(error)) throw error;
      await sleep(options.pollMs * (losses + 1), turnSignal);
    }
  }
  const endedAt = performance.now();
  if (fold.end !== null) return { fold, endedAt };
  // No terminal frame: the transcript is the truth.
  while (!turnSignal.aborted) {
    const stored = await client.readAnswer(projectId, conversation.id, started.messageId, turnSignal).catch(() => ({ state: 'running', text: '' }));
    if (stored.state !== 'running') {
      fold.end = stored.state === 'missing' ? 'stopped' : stored.state;
      fold.text = stored.text || fold.text;
      fold.pauseTools = stored.pauseTools ?? [];
      return { fold, endedAt: performance.now() };
    }
    await sleep(options.pollMs, turnSignal);
  }
  return { fold, endedAt: performance.now() };
}

async function runTurn(ctx, turn, allowed) {
  const { client, projectId, conversation, options, signal } = ctx;
  const attachments = [];
  for (const name of turn.files ?? []) {
    attachments.push(await client.uploadFile(projectId, conversation.id, { name, bytes: readFileSync(join(options.fixtures, name)), signal }));
  }
  const sentAt = performance.now();
  const started = await client.sendMessage(projectId, conversation.id, { text: turn.say, participantId: conversation.participantId, attachments, questionId: randomUUID().toLowerCase(), signal });
  const turnSignal = AbortSignal.any([signal, AbortSignal.timeout(options.turnTimeoutMs)]);
  const { fold, endedAt } = await follow(ctx, started, turnSignal);
  if (signal.aborted) throw new DOMException('stopped', 'AbortError');
  let end = fold.end;
  if (end === null) {
    end = 'timeout';
    await client.cancel(projectId, started.messageId).catch(() => {});
  }
  let text = fold.text;
  if (end === 'answered') {
    const stored = await client.readAnswer(projectId, conversation.id, started.messageId, signal).catch(() => null);
    if (stored?.state === 'answered' && stored.text !== '') text = stored.text;
  }
  const outcome = { end, text, pauseTools: fold.pauseTools };
  return {
    say: turn.say,
    end,
    check: evaluate(turn.check, outcome),
    text: text.slice(0, 4000),
    pauseTools: fold.pauseTools,
    executionId: started.executionId,
    firstWordMs: fold.firstTextAt === null ? null : Math.round(fold.firstTextAt - sentAt),
    totalMs: Math.round(endedAt - sentAt),
    ...(await readRecorded(ctx, started.executionId, allowed)),
  };
}

/** The sums over a job's turns. A sum is available only when every turn's figure is. */
export function sumTurns(turns) {
  if (turns.length === 0) {
    const none = { available: false, reason: 'no turn ran' };
    return { usage: none, tools: none, firstWordMs: null, totalMs: 0 };
  }
  const usageOk = turns.every((t) => t.usage.available);
  const toolsOk = turns.every((t) => t.tools.available);
  const sum = (pick, ok) => (ok ? turns.reduce((a, t) => a + pick(t), 0) : null);
  const cacheOk = usageOk && turns.every((t) => t.usage.cacheReadTokens !== null);
  return {
    usage: {
      available: usageOk,
      reason: usageOk ? undefined : turns.find((t) => !t.usage.available).usage.reason,
      llmCalls: sum((t) => t.usage.llmCalls, usageOk),
      promptTokens: sum((t) => t.usage.promptTokens, usageOk),
      completionTokens: sum((t) => t.usage.completionTokens, usageOk),
      cacheReadTokens: sum((t) => t.usage.cacheReadTokens, cacheOk),
    },
    tools: {
      available: toolsOk,
      reason: toolsOk ? undefined : turns.find((t) => !t.tools.available).tools.reason,
      calls: sum((t) => t.tools.total, toolsOk),
      failed: sum((t) => t.tools.failed, toolsOk),
      invalid: sum((t) => t.tools.invalid ?? 0, toolsOk),
      wrong: sum((t) => t.tools.wrong, toolsOk),
    },
    firstWordMs: turns[0]?.firstWordMs ?? null,
    totalMs: turns.reduce((a, t) => a + t.totalMs, 0),
  };
}

/**
 * The platform refuses the agent itself: its circuit breaker or a kill switch suspended it (409, code
 * execution_suspended). Every later job would be refused the same way and be written down as not
 * solved, so the run stops instead, with the reason, and can be resumed once the agent is.
 */
export class RunHalted extends Error {
  constructor(message) {
    super(message);
    this.name = 'RunHalted';
  }
}
const isSuspension = (cause) => cause instanceof ApiError && cause.status === 409 && /suspend/i.test(cause.message);

/** One task, one repeat: its conversation, its turns, its result. */
export async function runJob(ctx, task, repeat) {
  const { client, projectId, options, signal } = ctx;
  const startedAt = new Date().toISOString();
  const allowed = new Set([...task.allowedTools, ...NEUTRAL_TOOLS]);
  const turns = [];
  let conversation = null;
  let error;
  try {
    const agentId = ctx.agents[task.agent];
    // One look at the agent per run of the benchmark, not per job.
    if (!ctx.versions.has(agentId)) ctx.versions.set(agentId, client.agentVersion(projectId, agentId, signal));
    const versionId = await ctx.versions.get(agentId);
    conversation = await client.createConversation(projectId, { name: `tool-surface-bench ${options.label} ${task.id} #${repeat}`, agentId, versionId, requestId: randomUUID().toLowerCase(), signal });
    for (const turn of task.turns) {
      turns.push(await runTurn({ ...ctx, conversation }, turn, allowed));
      if (turns.at(-1).end !== 'answered') break;
    }
  } catch (cause) {
    if (signal.aborted) throw cause;
    if (isSuspension(cause)) throw new RunHalted(`the platform refuses the agent of ${task.id} (${cause.message}). The agent is suspended, most likely by the circuit breaker: resume it (or switch the breaker off for the benchmark's own deployment) and run the same command again. Jobs on disk are kept.`);
    error = cause instanceof Error ? cause.message : String(cause);
  } finally {
    if (conversation && !options.keepConversations) await client.deleteConversation(projectId, conversation.id).catch(() => {});
  }
  const solved = error === undefined && turns.length === task.turns.length && turns.every((t) => t.check.pass);
  return { taskId: task.id, group: task.group, repeat, startedAt, solved, ...(error === undefined ? {} : { error }), ...sumTurns(turns), turns };
}

/** Run `jobs` with at most `parallel` at a time. Each finished job goes to `onResult`. */
export async function runPool(jobs, parallel, run, signal) {
  let next = 0;
  const worker = async () => {
    while (next < jobs.length && !signal.aborted) {
      const job = jobs[next++];
      try {
        await run(job);
      } catch (error) {
        if (!signal.aborted) throw error;
      }
    }
  };
  await Promise.all(Array.from({ length: Math.min(parallel, jobs.length) }, worker));
}

/**
 * The jobs still to run, repeat by repeat so that a stop leaves every task
 * with about the same number of results. With `retryErrors`, a job that ended
 * with an error, or whose run failed (the model service or the platform gave
 * up, which says nothing about the tools), is run again.
 */
export function pendingJobs(tasks, repeats, done, retryErrors) {
  const finished = new Set(done.filter((r) => !(retryErrors && (r.error !== undefined || r.turns?.some((turn) => turn.end === 'failed')))).map((r) => jobKey(r.taskId, r.repeat)));
  const jobs = [];
  for (let repeat = 1; repeat <= repeats; repeat++) {
    for (const task of tasks) if (!finished.has(jobKey(task.id, repeat))) jobs.push({ task, repeat });
  }
  return jobs;
}

/** The tasks of a run with their {{variables}} filled in; every missing variable is named at once. */
export function prepareTasks(tasks, agentsFile) {
  const problems = [];
  const prepared = [];
  for (const task of tasks) {
    if (typeof agentsFile.agents?.[task.agent] !== 'string') problems.push(`the agents file has no agent for the profile ${task.agent} (task ${task.id})`);
    try {
      prepared.push(withVariables(task, agentsFile.variables));
    } catch (error) {
      problems.push(`task ${task.id}: ${error.message}`);
    }
  }
  if (problems.length > 0) throw new Error(`the run cannot start:\n- ${[...new Set(problems)].join('\n- ')}\nChoose fewer tasks with --groups or --tasks, or complete the agents file.`);
  return prepared;
}
