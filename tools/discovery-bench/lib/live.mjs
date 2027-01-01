// A job against a deployment: the same transcript the offline run produces, read
// from the platform (the answer of each turn and the steps of its run). The
// harness answers a question of the model with the case's reply, and never
// answers an approval: a run that stops at one has asked a question.
import { randomUUID } from 'node:crypto';
import { GENERIC_REPLY, MAX_REPLIES } from './cases.mjs';
import { asksQuestion } from './sim.mjs';
import { runTurn } from './deploy.mjs';

/** One job (a request in a created catalogue). `ctx` holds the client, the project, the model, the id map, the ledger and the options. */
export async function runLiveJob(ctx, { context = [], request, reply = GENERIC_REPLY, answers = Array(MAX_REPLIES).fill(reply), label }) {
  const { client, projectId, ledger, idMap, options } = ctx;
  const conversationId = await client.createConversation(projectId, { name: `discovery-bench ${label}`, requestId: randomUUID().toLowerCase(), signal: ctx.signal });
  ledger.add({ id: conversationId, kind: 'conversation' });
  const events = [];
  const launches = [];
  let promptTokens = 0;
  let completionTokens = 0;
  let calls = 0;
  let unreadable = 0;
  let final = '';
  let ended = 'steps';
  let firstMs = null;
  const send = (text) => runTurn({ client, projectId, conversationId, text, model: ctx.model, orchestrator: true, questionId: randomUUID().toLowerCase(), idMap, options, signal: ctx.signal });
  try {
    // The turns of the chat before the request: the person's side is replayed, the answers are the model's own.
    for (const message of context.filter((m) => m.role === 'user')) await send(message.content);
    let text = request;
    for (let replies = 0; ; replies++) {
      const turn = await send(text);
      firstMs ??= turn.firstMs;
      events.push(...turn.steps.events);
      launches.push(...turn.steps.launches);
      unreadable += turn.steps.unreadable;
      promptTokens += turn.usage?.promptTokens ?? 0;
      completionTokens += turn.usage?.completionTokens ?? 0;
      calls += turn.usage?.calls ?? 0;
      if (turn.answer.state === 'paused') {
        ended = 'paused';
        break;
      }
      if (turn.answer.state !== 'answered') {
        ended = turn.answer.state === 'failed' ? 'failed' : 'empty';
        break;
      }
      const said = turn.answer.text.trim();
      if (said !== '' && asksQuestion(said) && replies < answers.length && !launches.some((l) => l.refused === undefined)) {
        events.push({ type: 'question', text: said.slice(0, 600), afterLaunch: launches.length > 0, reply: answers[replies] });
        text = answers[replies];
        continue;
      }
      final = said;
      ended = said === '' ? 'empty' : 'answered';
      break;
    }
  } finally {
    if (!options.keepConversations) {
      try {
        await client.deleteConversation(projectId, conversationId);
        ledger.remove(conversationId);
      } catch {
        // Stays in the ledger for `cleanup`.
      }
    }
  }
  return { events, launches, questions: events.filter((e) => e.type === 'question').length, invalid: 0, unreadable, final: final.slice(0, 4000), ended, calls, promptTokens, completionTokens, firstMs, discovery: null };
}

/**
 * The same plain questions asked with discovery on and off, in turn, for the
 * time to first token and the prompt tokens it adds. A pair in which the
 * "on" turn launched anything is left out: the measure is for a turn with no launch.
 */
export async function runPaired(ctx, { prompts, repeats }) {
  const { client, projectId, ledger, idMap, options } = ctx;
  const pairs = [];
  let dropped = 0;
  for (let repeat = 0; repeat < repeats; repeat++) {
    for (const [i, prompt] of prompts.entries()) {
      const arms = (repeat + i) % 2 === 0 ? [true, false] : [false, true];
      const got = {};
      for (const on of arms) {
        const conversationId = await client.createConversation(projectId, { name: `discovery-bench paired ${i}`, requestId: randomUUID().toLowerCase(), signal: ctx.signal });
        ledger.add({ id: conversationId, kind: 'conversation' });
        try {
          const turn = await runTurn({ client, projectId, conversationId, text: prompt, model: ctx.model, orchestrator: on, questionId: randomUUID().toLowerCase(), idMap, options, signal: ctx.signal });
          got[on ? 'on' : 'off'] = { ms: turn.firstMs, tokens: turn.usage?.promptTokens ?? null, launched: turn.steps.launches.length + turn.steps.unreadable > 0, answered: turn.answer.state === 'answered' };
        } finally {
          if (!options.keepConversations) {
            await client.deleteConversation(projectId, conversationId).then(() => ledger.remove(conversationId), () => {});
          }
        }
      }
      if (got.on?.answered && got.off?.answered && !got.on.launched) pairs.push({ prompt: i, repeat, on: got.on, off: got.off });
      else dropped++;
    }
  }
  return { pairs, dropped };
}
