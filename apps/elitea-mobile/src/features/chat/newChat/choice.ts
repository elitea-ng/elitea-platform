import type { Agent } from '@/api/queries/agents';
import type { ChatModel } from '@/api/queries/models';

/** What a new chat talks to: an agent, or a model (a plain model chat, no agent). */
export type Choice = { kind: 'agent'; key: string; agent: Agent } | { kind: 'model'; key: string; model: ChatModel };

export function agentChoice(agent: Agent, key: string = `agent:${agent.id}`): Choice {
  return { kind: 'agent', key, agent };
}

export function modelChoice(model: ChatModel): Choice {
  return { kind: 'model', key: `model:${model.projectId}:${model.name}`, model };
}

/** The chip's words: "Default model" while the project default is used, else the name. */
export function chipLabel(choice: Choice | null): string {
  if (choice === null) return 'Default model';
  return choice.kind === 'agent' ? choice.agent.name : choice.model.displayName;
}

/** The sentence under the composer when the first message cannot start a chat yet; null when it can. */
export function cannotStartReason(input: { online: boolean; target: Choice | null; loading: boolean; waitingForAgent?: boolean }): string | null {
  if (!input.online) return "You're offline. Connect to start your chat.";
  // The agent Siri or a shortcut named is still being read: the message must not go to the default model.
  if (input.waitingForAgent === true) return 'Still loading the agent. Try again in a moment.';
  if (input.target !== null) return null;
  return input.loading ? 'Still loading the default model. Try again in a moment.' : 'Choose an agent or a model first.';
}
