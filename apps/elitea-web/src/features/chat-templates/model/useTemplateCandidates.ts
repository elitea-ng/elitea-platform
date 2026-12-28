/**
 * What a chat template can hold, read for the template dialog's picker: the project's own agents, pipelines,
 * toolkits, MCPs and skills, one kind at a time, searched by name.
 *
 * The rows are the ones the chat's "+" menu lists (`useParticipants`), narrowed to the project's own. A template names
 * a participant by its ids; whether the person who opens a chat may use it is decided when the chat opens, not here.
 */
import { useQuery } from '@tanstack/react-query';

import { parseObjectId } from '@elitea/client-core/ids';

import type { ParticipantEntityItem } from '@/entities/participant';
import { useParticipants } from '@/entities/participant';
import type { ChatTemplateParticipant } from '@/entities/chat-template';
import { listSkills } from '@/shared/api/generated/skills/skills';
import { unwrapListPage } from '@/shared/api/unwrap';
import { usePublicProjectId } from '@/shared/lib/hooks/usePublicProjectId';

export type TemplateKind = ChatTemplateParticipant['kind'];

/** One row of the picker. */
export interface TemplateCandidate {
  readonly kind: TemplateKind;
  readonly id: string;
  readonly name: string;
}

interface WireRow {
  readonly id?: unknown;
  readonly name?: unknown;
  readonly type?: unknown;
  readonly meta?: unknown;
}

function isMcp(row: WireRow): boolean {
  if (typeof row.type === 'string' && (row.type === 'mcp' || row.type.startsWith('mcp_'))) return true;
  return typeof row.meta === 'object' && row.meta !== null && (row.meta as Readonly<Record<string, unknown>>)['mcp'] === true;
}

function toCandidate(kind: TemplateKind, row: WireRow, label: string): TemplateCandidate | undefined {
  const id = parseObjectId(row.id);
  return id === null ? undefined : { kind, id, name: label };
}

function fromParticipants(kind: TemplateKind, items: readonly ParticipantEntityItem[]): readonly TemplateCandidate[] {
  const wanted = (item: ParticipantEntityItem): boolean => {
    if (item.isPublic) return false;
    if (kind === 'agent') return item.participantType === 'application';
    if (kind === 'pipeline') return item.participantType === 'pipeline';
    return item.participantType === 'toolkit' && isMcp(item.data) === (kind === 'mcp');
  };
  return items.filter(wanted).flatMap((item) => toCandidate(kind, item.data, item.label) ?? []);
}

export interface TemplateCandidates {
  readonly items: readonly TemplateCandidate[];
  readonly isLoading: boolean;
  readonly isError: boolean;
}

/** The skills page the picker offers: the project's first hundred matching the search. */
const SKILL_PAGE_SIZE = 100;

function useSkillCandidates(projectId: string, query: string, enabled: boolean): TemplateCandidates {
  const read = useQuery({
    queryKey: ['chat-template-skills', projectId],
    enabled,
    queryFn: async () => unwrapListPage<WireRow>(await listSkills(projectId, { page: 1, page_size: SKILL_PAGE_SIZE }), 'chatTemplates.skills').rows,
  });
  const needle = query.trim().toLowerCase();
  const items = (read.data ?? []).flatMap((row) => {
    const name = typeof row.name === 'string' ? row.name : '';
    return needle === '' || name.toLowerCase().includes(needle) ? (toCandidate('skill', row, name) ?? []) : [];
  });
  return { items, isLoading: read.isPending && enabled, isError: read.isError };
}

export function useTemplateCandidates(projectId: string, kind: TemplateKind, query: string): TemplateCandidates {
  const entities = kind !== 'skill';
  const publicProjectId = usePublicProjectId();
  const browse = useParticipants({
    projectId,
    publicProjectId,
    canListPublicAgents: false,
    query,
    types: kind === 'agent' || kind === 'pipeline' ? ['application'] : ['toolkit'],
    enabled: entities,
  });
  const skills = useSkillCandidates(projectId, query, !entities);
  if (!entities) return skills;
  return { items: fromParticipants(kind, browse.participants), isLoading: browse.isLoading, isError: browse.isError };
}
