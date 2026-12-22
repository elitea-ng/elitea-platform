/**
 * Hand a paused run to the person and send the decision.
 *
 * An approval is a security decision, so these rules hold everywhere here:
 * - nothing is sent without a choice of the person in this dialog;
 * - the choice that is selected first is "decide later"; Esc means the same;
 * - no dialog has a timeout, and a session without dialogs decides nothing;
 * - what the person cannot see completely cannot be approved from Pi;
 * - all text of the pause is untrusted. It is quoted and bounded, and the
 *   facts stand below it, next to the choices, where it cannot push them away.
 */
import { randomBytes } from "node:crypto";
import type { ExtensionContext } from "@earendil-works/pi-coding-agent";
import { ApiError, errorText, sleepFor } from "./core/api.ts";
import { repeatablePost, startedIds, webLink } from "./core/ask.ts";
import { asRecord, asString, pauseKey, type AuthRequest, type Interrupt, type Pause } from "./core/pause.ts";
import { quoted, rowsOf, safeJson, safeLine, safeText } from "./core/safe-text.ts";
import { readAnswer, type TurnRef } from "./core/transcript.ts";
import type { Decide, Decision, Deps } from "./core/turn.ts";

/** Longer arguments or messages do not fit a dialog; they are answered in the web app. */
export const MAX_SHOWN = 8_000;
/** Rows of one text in a dialog; `quoted` cuts there too. */
const MAX_ROWS = 60;
/** The ledger's limit of a decision's value (ExecutionInterruptDecisionRequest.value). */
const MAX_VALUE = 8_192;

export const LATER = "Decide later (the run keeps waiting)";
const APPROVE = "Approve once";
const REJECT = "Reject";
const COMMENT = "Reject with a comment";
const EDIT_ARGUMENTS = "Edit the arguments, then run";
const EDIT_VALUE = "Edit the value, then continue";
const ANSWER = "Answer";
const SKIP = "Skip the sign-in (the run goes on without it)";
const SIGNED_IN = "I signed in in the web app: look again";
const CONTINUE_OUTPUT = "Continue the answer (uses more budget)";
const KEEP_OUTPUT = "Keep the answer as it is";
const DONE = "Done";
const OTHER = "Something else";

interface Chosen {
  action: string;
  value?: unknown;
}

/** One dialog at a time: two runs that pause together ask one after the other. */
export class DialogQueue {
  private tail: Promise<unknown> = Promise.resolve();
  run<T>(task: () => Promise<T>): Promise<T> {
    const result = this.tail.then(task);
    this.tail = result.catch(() => undefined);
    return result;
  }
}

export function canAsk(ctx: ExtensionContext): boolean {
  return ctx.hasUI !== false && typeof ctx.ui?.select === "function";
}

/** Select from `options`; the first one must be harmless, because it is preselected. */
async function choose(ctx: ExtensionContext, title: string, options: string[], signal?: AbortSignal): Promise<string | undefined> {
  if (signal?.aborted) return undefined;
  const picked = await ctx.ui.select(title, options, { signal });
  // Only an offered choice counts, and only while the caller still waits.
  return signal?.aborted || picked === undefined || !options.includes(picked) ? undefined : picked;
}

/** Which run a dialog is about. */
function runLines(ref: TurnRef, origin: string): string[] {
  return [
    ...(ref.about ? [`Asked:   ${safeLine(ref.about, 160)}`] : []),
    `Run:     answer ${ref.messageId} in conversation ${ref.conversationId ? `#${ref.conversationId}` : ref.conversationUuid}`,
    `Project: #${ref.projectId} on ${origin}`,
  ];
}

const agentOf = (ref: TurnRef) => safeLine(ref.agent ?? "not known to Pi; see the run in the web app", 120);

function describeInterrupt(interrupt: Interrupt, ref: TurnRef, origin: string, position: string): string {
  const lines: string[] = [`Elitea needs your decision${position}`, ""];
  if (interrupt.message) lines.push("Message from the run:", quoted(interrupt.message, MAX_SHOWN));
  if (interrupt.policyMessage && interrupt.policyMessage !== interrupt.message) lines.push("Policy:", quoted(interrupt.policyMessage, MAX_SHOWN));
  if (interrupt.toolArgs !== null) lines.push("Arguments:", quoted(interrupt.toolArgs, MAX_SHOWN));
  lines.push("");
  const agent = agentOf(ref);
  lines.push(`Agent:   ${interrupt.parentAgentName ? `${agent} > ${safeLine(interrupt.parentAgentName, 120)}` : agent}`);
  if (interrupt.toolName) lines.push(`Tool:    ${safeLine(interrupt.toolName, 200)}`);
  else if (interrupt.nodeName) lines.push(`Step:    ${safeLine(interrupt.nodeName, 200)}`);
  if (interrupt.toolkitName || interrupt.toolkitType) {
    lines.push(`Target:  ${[interrupt.toolkitName, interrupt.toolkitType && `(${interrupt.toolkitType})`].filter(Boolean).map((t) => safeLine(t, 120)).join(" ")}`);
  }
  if (interrupt.actionLabel) lines.push(`Action:  ${safeLine(interrupt.actionLabel, 200)}`);
  lines.push(...runLines(ref, origin));
  return lines.join("\n");
}

/** Why the person cannot see all of what an approval allows, or null when they can. */
function notShown(interrupt: Interrupt): string | null {
  const tooLong = (text: string | null) => text !== null && (text.length > MAX_SHOWN || rowsOf(text) > MAX_ROWS);
  // `describeInterrupt` cuts the policy text sooner, so it has the same limit as `quoted`.
  if (tooLong(interrupt.toolArgs) || tooLong(interrupt.message) || tooLong(interrupt.policyMessage)) {
    return "The request is too long to show here completely, so it cannot be approved from Pi.";
  }
  const isTool = interrupt.toolName !== null || interrupt.guardrailType === "sensitive_tool";
  if (isTool && interrupt.toolArgs === null) return "The server did not send the arguments, so this cannot be approved from Pi.";
  return null;
}

interface Question {
  key: string;
  text: string;
  options: string[];
  many: boolean;
  other: boolean;
  optional: boolean;
}

/** The ask_user questions; the shape is the one the web and mobile clients read. */
function questionsOf(interrupt: Interrupt): Question[] {
  return interrupt.questions.map(asRecord).filter((q): q is Record<string, unknown> => q !== null).map((q, index) => {
    const options = (Array.isArray(q.options) ? q.options : [])
      .map((o) => asString(asRecord(o)?.label)).filter((label): label is string => label !== null).slice(0, 20);
    return {
      key: asString(q.id) ?? `q${index + 1}`,
      text: asString(q.question) ?? asString(q.header) ?? "Your answer",
      options,
      many: q.multiSelect === true || q.multi_select === true,
      other: q.allow_other === true || options.length === 0,
      optional: q.optional === true,
    };
  });
}

/** Ask the questions of an ask_user pause. Undefined when the person stops in between. */
async function askQuestions(ctx: ExtensionContext, interrupt: Interrupt, signal?: AbortSignal): Promise<unknown> {
  const text = async (title: string) => {
    const typed = signal?.aborted ? undefined : await ctx.ui.input(title, undefined, { signal });
    return signal?.aborted || typed === undefined || typed.trim() === "" ? undefined : typed;
  };
  const questions = questionsOf(interrupt);
  if (questions.length === 0) return text(`The run asks:\n${quoted(interrupt.message ?? "Your answer")}`);
  const answers: Record<string, string | string[]> = {};
  for (const question of questions) {
    const title = `The run asks:\n${quoted(question.text)}`;
    const picked: string[] = [];
    let typed: string | undefined;
    // The label that is shown can differ from the one that is sent: map it back.
    const labels = new Map(question.options.map((option, i) => [`${i + 1}. ${safeLine(option, 200)}`, option]));
    if (labels.size > 0) {
      for (;;) {
        const left = [...labels.keys()].filter((label) => !picked.includes(labels.get(label) ?? ""));
        const extra = [...(question.many && picked.length > 0 ? [DONE] : []), ...(question.other ? [OTHER] : []), ...(question.optional && picked.length === 0 ? [DONE] : [])];
        const chosen = await choose(ctx, picked.length > 0 ? `${title}\nChosen: ${picked.map((p) => safeLine(p, 80)).join(", ")}` : title, [...left, ...extra], signal);
        if (chosen === undefined) return undefined;
        if (chosen === DONE) break;
        if (chosen === OTHER) {
          typed = await text(title);
          if (typed === undefined) return undefined;
          break;
        }
        picked.push(labels.get(chosen) ?? "");
        if (!question.many || left.length === 1) break;
      }
    } else {
      typed = await text(title);
      if (typed === undefined && !question.optional) return undefined;
    }
    if (question.many && picked.length + (typed ? 1 : 0) > 0) answers[question.key] = typed ? [...picked, typed] : picked;
    else if (typed ?? picked[0]) answers[question.key] = typed ?? picked[0];
  }
  return Object.keys(answers).length > 0 ? answers : undefined;
}

/** One interrupt, one dialog. Undefined when the person did not decide. */
async function askInterrupt(
  ctx: ExtensionContext, interrupt: Interrupt, ref: TurnRef, origin: string, position: string, signal?: AbortSignal,
): Promise<Chosen | undefined> {
  const offers = (action: string) => interrupt.actions.includes(action);
  if (offers("answer")) {
    const title = `${describeInterrupt(interrupt, ref, origin, position)}`;
    if (await choose(ctx, title, [LATER, ANSWER], signal) !== ANSWER) return undefined;
    const value = await askQuestions(ctx, interrupt, signal);
    return value === undefined ? undefined : { action: "answer", value };
  }
  const hidden = notShown(interrupt);
  const edit = interrupt.toolArgs !== null ? EDIT_ARGUMENTS : EDIT_VALUE;
  const options = [
    LATER,
    ...(offers("approve") && !hidden ? [APPROVE] : []),
    ...(offers("edit") && !hidden ? [edit] : []),
    ...(offers("reject") ? [REJECT] : []),
    ...(offers("block_with_comment") ? [COMMENT] : []),
  ];
  if (options.length === 1) return undefined;
  let title = describeInterrupt(interrupt, ref, origin, position);
  if (hidden) title += `\n\n${hidden} See it in the web app: ${webLink(origin, ref)}`;
  for (;;) {
    const choice = await choose(ctx, title, options, signal);
    if (choice === APPROVE) return { action: "approve" };
    if (choice === REJECT) return { action: "reject" };
    if (choice === COMMENT) {
      const comment = await ctx.ui.input("Why do you reject it? The agent reads this comment.", undefined, { signal });
      if (comment !== undefined && comment.trim() !== "" && !signal?.aborted) return { action: "block_with_comment", value: comment.slice(0, MAX_VALUE) };
      continue; // nothing typed: back to the choices
    }
    if (choice === edit) {
      const edited = await ctx.ui.editor(interrupt.toolArgs !== null ? "Edit the arguments (JSON)" : "Edit the value", safeJson(interrupt.toolArgs ?? ""));
      if (signal?.aborted) return undefined;
      if (edited === undefined || edited.trim() === "") continue;
      if (edited.length > MAX_VALUE) {
        ctx.ui.notify(`The value is longer than ${MAX_VALUE} characters.`, "warning");
        continue;
      }
      if (interrupt.toolArgs !== null) {
        try {
          if (asRecord(JSON.parse(edited)) === null) throw new Error("not an object");
        } catch {
          ctx.ui.notify("The arguments must be a JSON object.", "warning");
          continue;
        }
      }
      return { action: "edit", value: edited };
    }
    return undefined;
  }
}

/** A card of the interrupt ledger as the pause it describes (ExecutionInterruptCard). */
function cardInterrupt(card: Record<string, unknown>): Interrupt {
  const display = asRecord(card.display) ?? {};
  const args = asString(display.tool_args_json);
  let shown = args;
  try {
    if (args !== null) shown = JSON.stringify(JSON.parse(args), null, 2);
  } catch { /* show the text as it is */ }
  const path = (Array.isArray(card.parent_agent_path) ? card.parent_agent_path : []).map((tier) => asString(asRecord(tier)?.name)).filter(Boolean);
  return {
    interruptId: asString(card.interrupt_id) ?? asString(card.interrupt_key) ?? "",
    toolCallId: asString(display.tool_call_id),
    message: asString(display.message),
    actions: Array.isArray(card.available_actions) ? card.available_actions.filter((a): a is string => typeof a === "string") : [],
    guardrailType: asString(display.guardrail_type),
    actionLabel: asString(display.action_label),
    policyMessage: asString(display.policy_message),
    nodeName: asString(display.node_name),
    toolName: asString(display.tool_name),
    toolkitName: asString(display.toolkit_name),
    toolkitType: asString(display.toolkit_type),
    toolArgs: shown,
    questions: [],
    parentAgentName: path.length > 0 ? path.join(" > ") : asString(card.parent_agent_name),
    childThreadId: null,
  };
}

export interface DecideOptions {
  signal?: AbortSignal;
  queue: DialogQueue;
}

export function makeDecide(deps: Deps, ctx: ExtensionContext, options: DecideOptions): Decide {
  const { signal } = options;
  const waiting = (reason: string): Decision => ({ type: "waiting", reason });
  const undecided = waiting("You did not decide.");

  /** POST a continuation once. It is never repeated blindly: the transcript says what happened. */
  const resume = async (pause: Pause, ref: TurnRef, contract: string, body: Record<string, unknown>): Promise<Decision> => {
    // The pause can be answered elsewhere while the dialog is open. Send only for the pause that was shown.
    if (pause.kind !== "output_limit") {
      let now = await readAnswer(deps.client, ref, signal).catch(() => null);
      for (let tries = 0; tries < 5 && now?.state === "running" && now.executionId === ref.executionId; tries++) {
        // The row lags behind the stream that announced the pause.
        await sleepFor(300, signal);
        now = await readAnswer(deps.client, ref, signal).catch(() => null);
      }
      if (now === null) return waiting("Your decision was not sent, because the server could not be read.");
      if (now.state !== "paused" || pauseKey(now.pause) !== pauseKey(pause)) return { type: "recheck", why: "not_sent" };
    }
    if (signal?.aborted) return waiting("Your decision was not sent.");
    try {
      const started = await deps.client.post<Record<string, unknown>>(
        `/elitea_core/continue_predict/prompt_lib/${ref.projectId}/${encodeURIComponent(ref.conversationUuid)}`,
        { project_id: ref.projectId, conversation_uuid: ref.conversationUuid, message_id: ref.messageId, ...body },
        { params: { execution_contract: contract } },
      );
      return { type: "continued", ...startedIds(started) };
    } catch (error) {
      if (!(error instanceof ApiError)) throw error;
      if (error.code?.endsWith("_already_resolved")) return { type: "recheck", why: "not_sent" };
      if (error.kind === "transport" || error.kind === "server") return { type: "recheck", why: "unknown" };
      return waiting(`The server did not take the decision: ${errorText(error)}.`);
    }
  };

  const approvals = async (pause: Extract<Pause, { kind: "approval" }>, ref: TurnRef): Promise<Decision> => {
    const chosen: Array<{ interrupt: Interrupt; decision: Chosen }> = [];
    for (const [i, interrupt] of pause.interrupts.entries()) {
      const position = pause.interrupts.length > 1 ? ` (${i + 1} of ${pause.interrupts.length})` : "";
      const decision = await askInterrupt(ctx, interrupt, ref, deps.origin, position, signal);
      // One request answers all of them; a part is not sent.
      if (!decision) return undecided;
      chosen.push({ interrupt, decision });
    }
    return resume(pause, ref, "agent.continue.hitl.v1", {
      ...(pause.threadId ? { thread_id: pause.threadId } : {}),
      hitl_resume: true,
      // Always with the id of the request that was shown, also for a single one: Main refuses
      // it when another request waits by then (continue.go decisionsMatchCurrentHITLInterrupts).
      hitl_decisions: chosen.map(({ interrupt, decision }) => ({
        interrupt_id: interrupt.interruptId,
        ...(interrupt.toolCallId ? { tool_call_id: interrupt.toolCallId } : {}),
        action: decision.action,
        ...(decision.value === undefined ? {} : { value: decision.value }),
      })),
    });
  };

  const signIns = async (pause: Extract<Pause, { kind: "sign_in" }>, ref: TurnRef): Promise<Decision> => {
    const link = webLink(deps.origin, ref);
    const describe = (request: AuthRequest) => [
      `Toolkit: ${safeLine(request.toolkitName ?? "not named", 120)}${request.toolName ? `, tool ${safeLine(request.toolName, 120)}` : ""}`,
      `Server:  ${safeLine(request.serverUrl ?? "not named", 300)}`,
      ...(request.authorizationEndpoint?.startsWith("https://") ? [`Sign-in: ${safeLine(request.authorizationEndpoint, 300)}`] : []),
    ].join("\n");
    const title = [
      "The run needs a sign-in to an MCP server.", "",
      pause.requests.map(describe).join("\n\n"), "",
      `Agent:   ${agentOf(ref)}`, ...runLines(ref, deps.origin), "",
      `Sign in on the run's card in the web app: ${link}`,
      "Pi does not see or store that sign-in.",
    ].join("\n");
    // The worker refuses a skip that does not name exactly the servers it declines (direct_hitl.rs validate_resolved).
    const declined = [...new Set(pause.requests.map((r) => r.serverUrl))].filter((url): url is string => url !== null);
    const named = pause.requests.every((r) => r.serverUrl !== null);
    const choice = await choose(ctx, title, [LATER, SIGNED_IN, ...(named ? [SKIP] : [])], signal);
    if (choice === SIGNED_IN) {
      const now = await readAnswer(deps.client, ref, signal).catch(() => null);
      if (now?.state === "paused" && pauseKey(now.pause) === pauseKey(pause)) return waiting("The server has no sign-in for this run yet.");
      return { type: "recheck", why: "look" };
    }
    if (choice !== SKIP) return undecided;
    const [first, ...more] = pause.requests;
    return resume(pause, ref, "agent.continue.authorization.v1", {
      ...(pause.threadId ? { thread_id: pause.threadId } : {}),
      // All three are required; Pi has no tokens to give.
      mcp_tokens: {}, ignored_mcp_servers: [], user_declined_mcp_servers: declined,
      ...(more.length === 0
        ? { hitl_resume: false, authorization_request_id: first.requestId, authorization_action: "skip" }
        : {
          hitl_resume: true,
          hitl_decisions: pause.requests.map((r) => ({
            interrupt_id: r.requestId, ...(r.toolCallId ? { tool_call_id: r.toolCallId } : {}), guardrail_type: "mcp_auth", action: "skip",
          })),
        }),
    });
  };

  const cards = async (ref: TurnRef): Promise<Decision> => {
    const base = taskPath(ref);
    const { open, forPerson } = await pendingCards(deps, ref, signal);
    if (open.length > 0 && forPerson.length === 0) return waiting(await describeWaits(deps, base, signal));
    let sent = 0;
    for (const [i, row] of forPerson.entries()) {
      const card = asRecord(row.card) ?? {};
      const interrupt = cardInterrupt(card);
      const position = forPerson.length > 1 ? ` (${i + 1} of ${forPerson.length})` : "";
      let decision: Chosen | undefined;
      if (card.kind === "delegated_auth") {
        const title = `${describeInterrupt(interrupt, ref, deps.origin, position)}\n\nSign in on the run's card in the web app: ${webLink(deps.origin, ref)}`;
        const offered = interrupt.actions.includes("skip") ? [LATER, SKIP] : [];
        if (offered.length > 0 && await choose(ctx, title, offered, signal) === SKIP) decision = { action: "skip" };
      } else {
        decision = await askInterrupt(ctx, interrupt, ref, deps.origin, position, signal);
      }
      if (!decision) return sent === 0 ? undecided : waiting(`${sent} of ${forPerson.length} decisions are sent; the others still wait.`);
      if (typeof card.interrupt_key !== "string" || !/^[0-9a-f]{64}$/.test(card.interrupt_key)) return waiting("The server did not name the request.");
      const value = decision.value === undefined ? "" : typeof decision.value === "string" ? decision.value : JSON.stringify(decision.value);
      try {
        // Idempotent on request_id: a lost answer is repeated with the same id and bytes.
        await repeatablePost(deps.client, `${base}/interrupts/${card.interrupt_key}/decision`, {
          request_id: randomBytes(32).toString("hex"), expected_revision: row.revision, action: decision.action, value,
        }, { signal, stepMs: 500 });
        sent++;
      } catch (error) {
        if (!(error instanceof ApiError)) throw error;
        // Someone answered this card elsewhere; the next ones still need a person.
        if (error.code === "agent_interrupt_already_resolved") continue;
        if (error.code === "interrupt_action_not_allowed") return waiting("This request cannot be answered from Pi. Answer it in the web app.");
        return waiting(`The server did not take the decision: ${errorText(error)}.`);
      }
    }
    return { type: "recheck", why: sent > 0 ? "sent" : "not_sent" };
  };

  const decide = async (pause: Pause, ref: TurnRef): Promise<Decision> => {
    if (pause.kind === "unknown") return waiting("This version of the extension cannot show the request.");
    if (!canAsk(ctx)) {
      // CI waits need nobody: say what they wait for, also without dialogs.
      if (pause.kind === "cards") {
        const facts = await describeWaits(deps, taskPath(ref), signal);
        return waiting(`${facts} This session has no dialogs, so Pi decided nothing.`);
      }
      return waiting("This session has no dialogs, so Pi decided nothing.");
    }
    if (pause.kind === "approval") return approvals(pause, ref);
    if (pause.kind === "sign_in") return signIns(pause, ref);
    if (pause.kind === "cards") return cards(ref);
    const choice = await choose(ctx, ["The answer stopped at the model's output limit.", "", `Agent:   ${agentOf(ref)}`, ...runLines(ref, deps.origin)].join("\n"), [KEEP_OUTPUT, CONTINUE_OUTPUT], signal);
    if (choice !== CONTINUE_OUTPUT) return waiting("The answer stopped at the output limit.");
    // `thread_id` must be absent here, or the server refuses the request.
    return resume(pause, ref, "agent.continue.output-limit.v1", {});
  };

  return (pause, ref) => options.queue.run(async () => {
    try {
      return await decide(pause, ref);
    } catch (error) {
      // A pause that cannot be read stays a pause; it is never a failed run.
      return waiting(errorText(error));
    }
  });
}

const taskPath = (ref: TurnRef) => `/elitea_core/task/prompt_lib/${ref.projectId}/${encodeURIComponent(ref.messageId)}`;

/** The open cards of a run that is parked on the interrupt ledger: does a person have to act, and for what. */
export async function openCards(deps: Deps, ref: TurnRef, signal?: AbortSignal): Promise<{ person: boolean; key: string; facts: string }> {
  const { open, forPerson } = await pendingCards(deps, ref, signal);
  if (forPerson.length === 0) return { person: false, key: "", facts: open.length > 0 ? await describeWaits(deps, taskPath(ref), signal) : "" };
  const names = forPerson.map((row) => cardInterrupt(asRecord(row.card) ?? {})).map((i) => safeLine(i.actionLabel ?? i.toolName ?? i.nodeName ?? "a question", 120));
  return {
    person: true,
    key: `cards:${forPerson.map((row) => String(asRecord(row.card)?.interrupt_key)).sort().join(",")}`,
    facts: `It waits for ${forPerson.length === 1 ? "a decision" : `${forPerson.length} decisions`}: ${names.join(", ")}.`,
  };
}

async function pendingCards(deps: Deps, ref: TurnRef, signal?: AbortSignal) {
  const listing = await deps.client.get<Record<string, unknown>>(`${taskPath(ref)}/interrupts`, { signal });
  const open = (Array.isArray(listing?.interrupts) ? listing.interrupts : []).map(asRecord)
    .filter((row): row is Record<string, unknown> => row?.state === "PENDING" && asRecord(row.card) !== null);
  return { open, forPerson: open.filter((row) => asRecord(row.card)?.kind !== "external_condition") };
}

/** What the run's CI waits wait for, one line each (ExternalWait). */
async function describeWaits(deps: Deps, base: string, signal?: AbortSignal): Promise<string> {
  const listing = await deps.client.get<Record<string, unknown>>(`${base}/external-waits`, { signal }).catch(() => null);
  const waits = (Array.isArray(listing?.waits) ? listing.waits : []).map(asRecord).filter((w): w is Record<string, unknown> => w !== null);
  if (waits.length === 0) return "It waits for a person or for a condition such as CI.";
  const lines = waits.slice(0, 16).map((wait) => {
    const target = `${safeLine(wait.repository, 200)}${typeof wait.pr_number === "number" ? `#${wait.pr_number}` : wait.ref ? `@${safeLine(wait.ref, 120)}` : ""}`;
    const checks = asRecord(wait.checks);
    const counts = checks ? `, ${Number(checks.passed)} of ${Number(checks.total)} checks passed, ${Number(checks.failed)} failed, ${Number(checks.running)} running` : "";
    return `CI of ${target}${counts}, until ${safeLine(wait.wait_until, 40)}`;
  });
  return safeText(`It waits for ${lines.join("; ")}. It continues by itself.`, 2_000);
}
