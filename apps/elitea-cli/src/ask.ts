/** `elitea ask` and `elitea resume`: ask an agent and follow the run, resuming a lost stream. */
import { isOldNumberId, parseObjectId, type ObjectId } from "./core/ids.ts";
import { ApiError } from "./core/api.ts";
import { MAX_ANSWER_CHARS, clampTimeout, createConversation, newQuestionId, sendQuestion, webLink } from "./core/ask.ts";
import { safeLine, safeText } from "./core/safe-text.ts";
import { readAnswer, type TurnRef } from "./core/transcript.ts";
import { followTurn, type TurnOutcome } from "./core/turn.ts";
import { EXIT } from "./failure.ts";
import { connect, resolveProject, sourceNote, type Connection } from "./connection.ts";
import type { Runtime } from "./io.ts";
import { UsageError } from "./paths.ts";
import { json } from "./output.ts";

const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;
const MAX_TIMEOUT_S = 600;

function timeoutOf(value: string | undefined): number {
  if (value === undefined) return clampTimeout(undefined);
  const seconds = Number(value);
  if (!/^\d+$/.test(value.trim()) || seconds < 1 || seconds > MAX_TIMEOUT_S) throw new UsageError(`--timeout is a number of seconds from 1 to ${MAX_TIMEOUT_S}`);
  return seconds * 1000;
}

function agentOf(value: string | undefined): ObjectId {
  const id = parseObjectId(value);
  if (id === null) {
    throw new UsageError(
      isOldNumberId(value)
        ? `elitea ask <agent> <question>: ${value} is an old agent number, which the platform no longer accepts. Use the agent's GUID (see the agent's page in the web app).`
        : "elitea ask <agent> <question>: the agent is its id, a GUID (see the agent's page in the web app).",
    );
  }
  return id;
}

async function questionOf(rt: Runtime, words: string[]): Promise<string> {
  let question = words.join(" ");
  if (question === "" || question === "-") {
    if (rt.io.stdinIsTTY && question === "") throw new UsageError("elitea ask <agent> <question>: the question is missing (or pipe it in on standard input).");
    question = await rt.io.readAll();
  }
  if (question.trim() === "") throw new UsageError("The question is empty.");
  return question;
}

/** Why a run is waiting, in the words of the person at the terminal. */
function waitsFor(outcome: TurnOutcome): string {
  const pause = outcome.pause;
  if (pause?.kind === "approval") {
    return `It waits for a person to decide: ${pause.interrupts.map((i) => safeLine(i.actionLabel ?? i.toolName ?? i.nodeName ?? "a step", 120)).join(", ")}.`;
  }
  if (pause?.kind === "sign_in") {
    return `It waits for a sign-in: ${pause.requests.map((r) => safeLine(r.toolkitName ?? r.serverUrl ?? "an MCP server", 120)).join(", ")}.`;
  }
  return "It waits for a person or for a condition such as CI.";
}

/** The command that reads the answer later; the run goes on without this terminal. */
function resumeCommand(ref: TurnRef, connection: Connection): string {
  return `elitea resume ${ref.conversationUuid} ${ref.messageId} --project ${ref.projectId}${connection.named ? ` --url ${connection.origin}` : ""}`;
}

/** Prints what a run came to. The answer is the only thing on standard output; the rest is for the person. */
export function report(rt: Runtime, outcome: TurnOutcome, connection: Connection, asJson: boolean): number {
  const { ref } = outcome;
  const link = webLink(connection.origin, ref);
  const answer = safeText(outcome.text, MAX_ANSWER_CHARS);
  const resume = resumeCommand(ref, connection);
  let code: number = EXIT.ok;
  let reason: string | undefined;
  let notes: string[] = [];
  switch (outcome.state) {
    case "answered":
      if (outcome.incomplete) notes = [`This is not the whole answer. Read it with: ${resume}`];
      if (outcome.outputLimit) notes = [...notes, `The answer stopped at the model's output limit. Continue it in the web app: ${link}`];
      break;
    case "failed":
      code = EXIT.failed;
      reason = `The run failed: ${safeText(outcome.failure?.message ?? "unknown reason", 2_000)}`;
      notes = [reason, ...(outcome.failure?.retryable ? ["The server says that a new try can work."] : [])];
      break;
    case "stopped":
      code = EXIT.failed;
      reason = "The run was stopped before it finished.";
      notes = [reason];
      break;
    case "parked":
      code = EXIT.pending;
      reason = `${waitsFor(outcome)}${outcome.reason ? ` ${safeText(outcome.reason, 1_000)}` : ""}`;
      notes = [`The run is parked. It did not fail and nothing was approved without a person. ${reason}`, `Answer it in the web app (${link}), then read the result with: ${resume}`];
      break;
    case "running":
      reason = safeText(outcome.reason ?? "The wait ended.", 1_000);
      if (outcome.ended === "cancelled") code = EXIT.interrupted;
      else if (outcome.ended === "lost") code = EXIT.temporary;
      else if (outcome.ended === "refused") code = outcome.signedOut ? EXIT.signedOut : EXIT.failed;
      else code = EXIT.pending;
      notes = [`${reason} The run continues on the server.`, `Read its answer with: ${resume}`];
      break;
  }
  if (asJson) {
    rt.io.out(`${json({
      state: outcome.state,
      answer: outcome.state === "answered" ? answer : answer || undefined,
      ...(reason ? { reason } : {}),
      conversation: ref.conversationUuid,
      answer_id: ref.messageId,
      execution_id: ref.executionId,
      project_id: ref.projectId,
      link,
      ...(outcome.state === "running" || outcome.state === "parked" || outcome.incomplete ? { resume } : {}),
    })}\n`);
  } else {
    // Only a finished answer goes to standard output, so a pipe never takes a partial one for the result.
    if (outcome.state === "answered") rt.io.out(`${answer === "" ? "" : `${answer}\n`}`);
    else if (answer !== "") rt.io.err(`Answer so far:\n${answer}\n`);
    for (const note of notes) rt.io.err(`${note}\n`);
    if (outcome.state === "answered" && answer === "") rt.io.err("The agent finished without an answer text.\n");
  }
  return code;
}

export async function ask(rt: Runtime, options: { url?: string; project?: string; timeout?: string; json: boolean; words: string[] }): Promise<number> {
  const [agentWord, ...rest] = options.words;
  const agentId = agentOf(agentWord);
  const timeoutMs = timeoutOf(options.timeout);
  const question = await questionOf(rt, rest);
  const connection = await connect(rt, options.url);
  const resolution = await resolveProject(rt, connection, options.project);
  const project = resolution.project;
  // The project may come from a repository file: say where the question goes before it is sent.
  rt.io.err(`Asking agent #${agentId} in ${safeLine(project.name, 80)} (#${project.id}, ${sourceNote(resolution)})...\n`);

  const stepMs = rt.stepMs;
  const questionId = newQuestionId();
  const base = { projectId: project.id, question, questionId, signal: rt.signal, ...(stepMs ? { stepMs } : {}) };
  const conversation = await createConversation(connection.api, { ...base, agentId });
  const ref = await sendQuestion(connection.api, { ...base, conversation });
  rt.io.err("Waiting for the answer (Ctrl-C stops waiting; the run goes on).\n");
  const outcome = await followTurn(
    { client: connection.api, origin: connection.origin, getToken: () => connection.session.accessToken(rt.signal) },
    ref,
    { timeoutMs, signal: rt.signal, maxChars: MAX_ANSWER_CHARS, ...(stepMs ? { stepMs } : {}) },
  );
  return report(rt, outcome, connection, options.json);
}

export async function resume(rt: Runtime, options: { url?: string; project?: string; timeout?: string; json: boolean; words: string[] }): Promise<number> {
  const [conversation, answer, ...extra] = options.words;
  if (!conversation || !answer || extra.length > 0 || !UUID.test(conversation) || !UUID.test(answer)) {
    throw new UsageError("elitea resume <conversation> <answer>: both are the ids that elitea ask printed.");
  }
  const timeoutMs = timeoutOf(options.timeout);
  const connection = await connect(rt, options.url);
  const { project } = await resolveProject(rt, connection, options.project);
  const place = { projectId: project.id, conversationUuid: conversation.toLowerCase(), messageId: answer.toLowerCase() };
  const known = await readAnswer(connection.api, place, rt.signal);
  if (known.state === "missing") {
    throw new ApiError("not-found", `No such answer in the project ${safeLine(project.name, 80)} (#${project.id}). If the run was started in another project, name it with --project.`);
  }
  const ref: TurnRef = { ...place, executionId: known.state === "running" ? known.executionId ?? "" : "" };
  const stepMs = rt.stepMs;
  if (known.state === "running" && ref.executionId === "") {
    return report(rt, { state: "running", ref, text: "", ended: "timeout", reason: "The run is being finished." }, connection, options.json);
  }
  const outcome = await followTurn(
    { client: connection.api, origin: connection.origin, getToken: () => connection.session.accessToken(rt.signal) },
    ref,
    { timeoutMs, signal: rt.signal, maxChars: MAX_ANSWER_CHARS, known, ...(stepMs ? { stepMs } : {}) },
  );
  return report(rt, outcome, connection, options.json);
}
