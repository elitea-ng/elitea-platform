import type { ObjectId } from '@/api/ids';
/**
 * Query keys. Everything that belongs to one project lives under
 * `['p', projectId, …]`, so switching projects drops it with a single
 * `removeQueries({ queryKey: projectRoot(old) })`.
 */
export const queryKeys = {
  projects: () => ['projects'] as const,
  projectRoot: (projectId: ObjectId | null) => ['p', projectId] as const,
  conversations: (projectId: ObjectId | null) => ['p', projectId, 'conversations'] as const,
  /** The Local work list (desktop agent threads, `source=local_work`); a separate list from `conversations`. */
  localWork: (projectId: ObjectId | null) => ['p', projectId, 'localWork'] as const,
  /** Whether answers in the project's chats may be scored (client contract 1.149). */
  monitoringNotice: (projectId: ObjectId | null) => ['p', projectId, 'monitoringNotice'] as const,
  /** The project's archived chats (`archived=only`, client contract 1.10); online only, never in the offline store. */
  archived: (projectId: ObjectId | null) => ['p', projectId, 'archived'] as const,
  /** One Local work thread's handoff state (the cloud executor banner), keyed below by conversation id. */
  handoff: (projectId: ObjectId | null, conversationUuid: string) => ['p', projectId, 'handoff', conversationUuid] as const,
  /** The GitHub and GitLab configurations a cloud thread's owner may push through (the project's, then their own). */
  forgeCredentials: (projectId: ObjectId | null, personalProjectId: ObjectId | null) => ['p', projectId, 'forge-credentials', personalProjectId] as const,
  /** The caller's permissions in a project (who may erase a cloud copy). */
  permissions: (projectId: ObjectId | null) => ['p', projectId, 'permissions'] as const,
  conversation: (projectId: ObjectId | null, conversationId: string) =>
    ['p', projectId, 'conversation', conversationId] as const,
  agents: (projectId: ObjectId | null) => ['p', projectId, 'agents'] as const,
  models: (projectId: ObjectId | null) => ['p', projectId, 'models'] as const,
  /** The web search toolkit a new chat starts with, by the person's own setting. */
  defaultSearch: (projectId: ObjectId | null) => ['p', projectId, 'default-search'] as const,
  toolkits: (projectId: ObjectId | null) => ['p', projectId, 'toolkits'] as const,
  notifications: (projectId: ObjectId | null) => ['p', projectId, 'notifications'] as const,
  /** Persisted tool calls of a project's conversations (listMessageTraces), keyed below by conversation and groups. */
  traces: (projectId: ObjectId | null) => ['p', projectId, 'traces'] as const,
  /** The caller's like/dislike per answer (client contract 1.3), keyed below by message id. */
  feedback: (projectId: ObjectId | null) => ['p', projectId, 'feedback'] as const,
  /** Recommended agents for the empty new-chat screen (client contract 1.3). */
  recommendations: (projectId: ObjectId | null) => ['p', projectId, 'recommendations'] as const,
  /** The caller's own memories (client contract 1.3); online only, never in the offline store. */
  memories: (projectId: ObjectId | null) => ['p', projectId, 'memories'] as const,
  /** One agent's memory in the project (client contract 1.44); online only, never in the offline store. */
  agentMemory: (projectId: ObjectId | null, applicationId: ObjectId | null) => ['p', projectId, 'agent-memory', applicationId] as const,
  /** One agent's delegation grants (client contract 1.59); online only, never in the offline store. */
  delegationGrants: (projectId: ObjectId | null, applicationId: ObjectId | null) => ['p', projectId, 'delegation-grants', applicationId] as const,
  /** Current-period usage against the budget (client contract 1.3), keyed below by scope. */
  usage: (projectId: ObjectId | null) => ['p', projectId, 'usage'] as const,
  /** The public agent catalogue as read from this project (client contract 1.3, Discover). */
  discover: (projectId: ObjectId | null) => ['p', projectId, 'discover'] as const,
};
