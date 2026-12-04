/** Fail-closed unattended-grant resolver for `useChatBoxSend` when an addressed `application` target omits `entity_settings.agent_type`. */
import { useCallback } from 'react';

import { ChatParticipantType, useFetchParticipantDetails } from '@/features/chat-participants';

import {
  hasExplicitAgentType,
  isApplicationParticipant,
  isPipelineParticipant,
} from './useChatBoxUnattended';

function asRecord(value: unknown): Record<string, unknown> | undefined {
  return typeof value === 'object' && value !== null ? (value as Record<string, unknown>) : undefined;
}

function readIdString(value: unknown): string | undefined {
  if (typeof value === 'number' && Number.isFinite(value)) return String(value);
  if (typeof value === 'string' && value.trim() !== '') return value.trim();
  return undefined;
}

function readCamelOrSnake(record: Record<string, unknown> | undefined, snake: string, camel: string): unknown {
  if (record === undefined) return undefined;
  return record[snake] ?? record[camel];
}

function findVersionName(versions: unknown, wantedVersionId: string): string {
  if (!Array.isArray(versions)) return '';
  for (const item of versions) {
    const entry = asRecord(item);
    if (entry !== undefined && readIdString(entry['id']) === wantedVersionId) {
      return typeof entry['name'] === 'string' ? entry['name'] : '';
    }
  }
  return '';
}

interface ApplicationCoordinates {
  readonly appId: string;
  readonly projectId: string;
  readonly versionId: string | undefined;
}

function readApplicationCoordinates(participant: unknown, fallbackProjectId: string | undefined): ApplicationCoordinates | undefined {
  const row = asRecord(participant);
  const meta = asRecord(readCamelOrSnake(row, 'entity_meta', 'entityMeta'));
  const settings = asRecord(readCamelOrSnake(row, 'entity_settings', 'entitySettings'));
  const appId = readIdString(meta?.['id']);
  const projectId = readIdString(readCamelOrSnake(meta, 'project_id', 'projectId')) ?? readIdString(fallbackProjectId);
  if (appId === undefined || projectId === undefined) return undefined;
  return { appId, projectId, versionId: readIdString(readCamelOrSnake(settings, 'version_id', 'versionId')) };
}

type FetchDetailsResult = ReturnType<typeof useFetchParticipantDetails>;

async function resolveConfirmedNonPipeline(
  coords: ApplicationCoordinates,
  fetchOriginalDetails: FetchDetailsResult['fetchOriginalDetails'],
  fetchOriginalVersionDetails: FetchDetailsResult['fetchOriginalVersionDetails'],
): Promise<boolean> {
  try {
    const details = await fetchOriginalDetails(ChatParticipantType.Applications, coords.appId, coords.projectId);
    if (isPipelineParticipant(details)) return false;
    let versionDetails = asRecord(details['version_details']);
    if (coords.versionId !== undefined && readIdString(versionDetails?.['id']) !== coords.versionId) {
      const versionName = findVersionName(details['versions'], coords.versionId);
      versionDetails = asRecord(
        await fetchOriginalVersionDetails(ChatParticipantType.Applications, coords.appId, coords.versionId, coords.projectId, versionName),
      );
    }
    if (isPipelineParticipant(details, versionDetails)) return false;
    return hasExplicitAgentType(versionDetails) || hasExplicitAgentType(details);
  } catch {
    return false;
  }
}

/** Returns a resolver that omits `unattended` for pipelines and fails closed when an `application` target's type cannot be confirmed non-pipeline. */
export function useResolveSendUnattendedGrant(
  fallbackProjectId: string | undefined,
  unattended: (() => Record<string, unknown> | undefined) | undefined,
): (participant: unknown) => Promise<Record<string, unknown> | undefined> {
  const { fetchOriginalDetails, fetchOriginalVersionDetails } = useFetchParticipantDetails();

  return useCallback(
    async (participant: unknown): Promise<Record<string, unknown> | undefined> => {
      if (unattended === undefined || isPipelineParticipant(participant)) return undefined;
      if (!isApplicationParticipant(participant) || hasExplicitAgentType(participant)) {
        return unattended();
      }
      const coords = readApplicationCoordinates(participant, fallbackProjectId);
      if (coords === undefined) return undefined;
      const confirmed = await resolveConfirmedNonPipeline(coords, fetchOriginalDetails, fetchOriginalVersionDetails);
      return confirmed ? unattended() : undefined;
    },
    [fallbackProjectId, fetchOriginalDetails, fetchOriginalVersionDetails, unattended],
  );
}
