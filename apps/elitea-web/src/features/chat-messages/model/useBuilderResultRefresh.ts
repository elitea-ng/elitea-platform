import { useCallback } from 'react';

import { useQueryClient } from '@tanstack/react-query';

import { invalidateBuilderFrame } from '../lib/builderResultInvalidation';
import type { ChatStreamFrame } from '../lib/chatStreamFrame';
import type { ProjectId } from '@elitea/client-core/ids';

/**
 * The stream's answer to a settled builder call (#3744): refresh the lists the
 * entity it wrote appears in. Handed to `useChatStreamTransport` as
 * `onToolSettled` by the surface that owns a QueryClient.
 */
export function useBuilderResultRefresh(): (projectId: ProjectId | undefined, frame: ChatStreamFrame) => void {
  const client = useQueryClient();
  return useCallback((projectId, frame) => { invalidateBuilderFrame(client, projectId, frame); }, [client]);
}
