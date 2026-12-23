/** The `elitea_run` tool: start a background run and return its ids at once. */
import { Type } from "typebox";
import type { ExtensionAPI } from "@earendil-works/pi-coding-agent";
import { errorText } from "./core/api.ts";
import { requireAgent, requireConversation, requireQuestion } from "./ask-tools.ts";
import { shortId, type Runs } from "./runs.ts";

export function registerRunTool(pi: ExtensionAPI, runs: Runs): void {
  pi.registerTool({
    name: "elitea_run",
    label: "Run Elitea agent in the background",
    description:
      "Start an Elitea agent or pipeline in the background and return at once. A message arrives in this session when the run ends or needs the person; " +
      "do not poll for it and do not start the run again. Use elitea_ask when the answer is needed now.",
    parameters: Type.Object({
      agentId: Type.Integer({ description: "Numeric agent or pipeline id to run" }),
      question: Type.String({ description: "The task, one string" }),
      conversationId: Type.Optional(Type.String({ description: "Continue this conversation; omitted: a new conversation" })),
    }),
    async execute(_id, params, signal, _onUpdate, ctx) {
      try {
        const record = await runs.start(ctx, {
          agentId: requireAgent(params.agentId),
          question: requireQuestion(params.question),
          conversationId: requireConversation(params.conversationId),
          signal: signal ?? ctx.signal,
        });
        const id = shortId(record.key);
        if (!record.ref) {
          // Not an error result: a model repeats a call that failed, and that would start a second run.
          const next = ctx.hasUI === false
            ? "Look for it in the web app."
            : "Pi repeats the same request at the next turn, and the server runs it once.";
          return {
            content: [{ type: "text" as const, text: `The server did not answer, so it is not known if run ${id} started. Do not start it again. ${next}` }],
            details: { state: "unknown", runId: id, projectId: record.projectId } as Record<string, unknown>,
          };
        }
        const resumeHint = `elitea_ask_resume conversationId=${record.ref.conversationUuid} answerId=${record.ref.messageId}`;
        // A print or json session ends with this turn, before a longer run does.
        const later = ctx.hasUI === false
          ? `This Pi session can end before the run. The run goes on; read its answer with: ${resumeHint}`
          : `A message arrives here when it ends or needs you. See it with /elitea-runs, stop it with /elitea-runs stop ${id}.`;
        return {
          content: [{ type: "text" as const, text: `Run ${id} started (execution ${record.ref.executionId}). ${later}` }],
          details: {
            state: "running", runId: id, executionId: record.ref.executionId, conversationId: record.ref.conversationUuid,
            answerId: record.ref.messageId, projectId: record.projectId, resumeHint,
          } as Record<string, unknown>,
        };
      } catch (error) {
        return { content: [{ type: "text" as const, text: errorText(error) }], details: { error: true } as Record<string, unknown>, isError: true };
      }
    },
  });
}
