/**
 * Console › Platform texts: the reads and writes of the two kinds of rows.
 *
 * Both live in the public project and are reached through the generic
 * configuration routes. The server lets only `platform.texts.manage` write
 * them; a view-only caller's mutations are guarded here too, so a control
 * that forgot to disable itself still sends nothing.
 */
import { useMemo } from 'react';

import {
  useCreateConfigurationMutation,
  useGetAvailableConfigurationsTypeQuery,
  useGetConfigurationsListQuery,
  useUpdateConfigurationMutation,
} from '@/shared/api/configurationsApi';
import { usePublicProjectScope } from '@/shared/lib/hooks/usePublicProjectId';

import { ADMIN_ITEM } from './adminItemIds';
import { useAdminWritable } from './adminWriteAccess';
import {
  ENVIRONMENT_SECTION,
  SERVICE_PROMPT_SECTION,
  buildInstructionRows,
  listedRows,
  type InstructionRow,
} from './platformTextsModel';

export interface PlatformTexts {
  readonly projectId: string;
  readonly writable: boolean;
  readonly isLoading: boolean;
  readonly isError: boolean;
  readonly instructions: readonly InstructionRow[];
  readonly environmentRow: ReturnType<typeof listedRows>[number] | undefined;
  readonly environmentTypes: ReturnType<typeof useGetAvailableConfigurationsTypeQuery>['data'];
  readonly saveInstruction: (row: InstructionRow, text: string) => Promise<void>;
  readonly saveEnvironment: (data: Record<string, unknown>) => Promise<void>;
  readonly isSaving: boolean;
}

export function usePlatformTexts(): PlatformTexts {
  const { publicProjectId, settled } = usePublicProjectScope();
  const enabled = settled && publicProjectId !== '';
  const access = useAdminWritable(ADMIN_ITEM.platformTexts);

  const prompts = useGetConfigurationsListQuery(
    { projectId: publicProjectId, section: SERVICE_PROMPT_SECTION, includeShared: true, pageSize: 100 },
    { enabled },
  );
  const environment = useGetConfigurationsListQuery(
    { projectId: publicProjectId, section: ENVIRONMENT_SECTION, includeShared: true, pageSize: 100 },
    { enabled },
  );
  const promptTypes = useGetAvailableConfigurationsTypeQuery({ section: SERVICE_PROMPT_SECTION }, { enabled });
  const environmentTypes = useGetAvailableConfigurationsTypeQuery({ section: ENVIRONMENT_SECTION }, { enabled });

  const create = access.guard(useCreateConfigurationMutation(publicProjectId));
  const update = access.guard(useUpdateConfigurationMutation(publicProjectId));

  const instructions = useMemo(
    () => buildInstructionRows(prompts.data, promptTypes.data),
    [prompts.data, promptTypes.data],
  );
  const environmentRow = useMemo(
    () => listedRows(environment.data).find((row) => row.section === ENVIRONMENT_SECTION),
    [environment.data],
  );

  const saveInstruction = async (row: InstructionRow, text: string): Promise<void> => {
    const data = { key: row.key, prompt: text };
    if (row.rowId !== undefined) {
      await update.mutateAsync({ configId: row.rowId, body: { label: row.label, shared: true, data } });
      return;
    }
    await create.mutateAsync({ elitea_title: row.key, label: row.label, type: 'service_prompt', shared: true, data });
  };

  const saveEnvironment = async (data: Record<string, unknown>): Promise<void> => {
    if (environmentRow !== undefined) {
      await update.mutateAsync({
        configId: String(environmentRow.id),
        body: { label: environmentRow.label, shared: true, data: { ...environmentRow.data, ...data } },
      });
      return;
    }
    await create.mutateAsync({
      elitea_title: ENVIRONMENT_SECTION,
      label: ENVIRONMENT_SECTION,
      type: ENVIRONMENT_SECTION,
      shared: true,
      data,
    });
  };

  return {
    projectId: publicProjectId,
    writable: access.writable,
    isLoading: !settled || prompts.isLoading || environment.isLoading || promptTypes.isLoading,
    isError: prompts.isError || environment.isError || promptTypes.isError,
    instructions,
    environmentRow,
    environmentTypes: environmentTypes.data,
    saveInstruction,
    saveEnvironment,
    isSaving: create.isPending || update.isPending,
  };
}
