/**
 * Query keys. Everything that belongs to one project lives under
 * `['p', projectId, …]`, so switching projects drops it with a single
 * `removeQueries({ queryKey: projectRoot(old) })`.
 */
export const queryKeys = {
  projects: () => ['projects'] as const,
  projectRoot: (projectId: number) => ['p', projectId] as const,
  conversations: (projectId: number) => ['p', projectId, 'conversations'] as const,
  /** The Local work list (desktop agent threads, `source=local_work`); a separate list from `conversations`. */
  localWork: (projectId: number) => ['p', projectId, 'localWork'] as const,
  /** Whether answers in the project's chats may be scored (client contract 1.149). */
  monitoringNotice: (projectId: number) => ['p', projectId, 'monitoringNotice'] as const,
  /** The project's archived chats (`archived=only`, client contract 1.10); online only, never in the offline store. */
  archived: (projectId: number) => ['p', projectId, 'archived'] as const,
  /** One Local work thread's handoff state (the cloud executor banner), keyed below by conversation uuid. */
  handoff: (projectId: number, conversationUuid: string) => ['p', projectId, 'handoff', conversationUuid] as const,
  /** The GitHub and GitLab configurations a cloud thread's owner may push through (the project's, then their own). */
  forgeCredentials: (projectId: number, personalProjectId: number | null) => ['p', projectId, 'forge-credentials', personalProjectId ?? 0] as const,
  /** The caller's permissions in a project (who may erase a cloud copy). */
  permissions: (projectId: number) => ['p', projectId, 'permissions'] as const,
  conversation: (projectId: number, conversationId: string) =>
    ['p', projectId, 'conversation', conversationId] as const,
  agents: (projectId: number) => ['p', projectId, 'agents'] as const,
  models: (projectId: number) => ['p', projectId, 'models'] as const,
  notifications: (projectId: number) => ['p', projectId, 'notifications'] as const,
  /** Persisted tool calls of a project's conversations (listMessageTraces), keyed below by conversation and groups. */
  traces: (projectId: number) => ['p', projectId, 'traces'] as const,
  /** The caller's like/dislike per answer (client contract 1.3), keyed below by message uuid. */
  feedback: (projectId: number) => ['p', projectId, 'feedback'] as const,
  /** Recommended agents for the empty new-chat screen (client contract 1.3). */
  recommendations: (projectId: number) => ['p', projectId, 'recommendations'] as const,
  /** The caller's own memories (client contract 1.3); online only, never in the offline store. */
  memories: (projectId: number) => ['p', projectId, 'memories'] as const,
  /** One agent's memory in the project (client contract 1.44); online only, never in the offline store. */
  agentMemory: (projectId: number, applicationId: number) => ['p', projectId, 'agent-memory', applicationId] as const,
  /** One agent's delegation grants (client contract 1.59); online only, never in the offline store. */
  delegationGrants: (projectId: number, applicationId: number) => ['p', projectId, 'delegation-grants', applicationId] as const,
  /** Current-period usage against the budget (client contract 1.3), keyed below by scope. */
  usage: (projectId: number) => ['p', projectId, 'usage'] as const,
  /** The public agent catalogue as read from this project (client contract 1.3, Discover). */
  discover: (projectId: number) => ['p', projectId, 'discover'] as const,
};
