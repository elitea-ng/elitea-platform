/**
 * Everything the AI Providers page needs, read once: the model connections of
 * the project (own, shared and the platform's), the catalogue the defaults are
 * chosen from, the stored connection checks, and the two facts that decide
 * what the caller may do (the right to edit, and whether the deployment lets a
 * project own models at all).
 */
import { useMemo } from 'react';

import { usePermissionList } from '@/shared/api/generated/auth/auth';
import type { Permission } from '@/shared/api/generated/model';
import { useRuntimeCapabilities } from '@/shared/api/runtimeCapabilities';
import { usePublicProjectScope } from '@/shared/lib/hooks/usePublicProjectId';
import { PERMISSIONS } from '@/shared/lib/permissions';

import { computeProjectGating, defaultValueOf } from './providerGating';

import { toCapabilityMap } from './modelConfiguration.helpers';
import { buildPageModel, shadowedByKey, type ProviderPageModel, type Purpose, type ShadowedBy } from './providerModel';
import { useConfigurationsBySection } from './useConfigurationsBySection';
import { useDefaultModelSaving, type DefaultModelSaving } from './useDefaultModelSaving';
import { useModelOptions, type ModelOptionsResult } from './useModelOptions';
import {
  collectConfigurationIds,
  useStoredConnectionHealth,
  type UseStoredConnectionHealthResult,
} from './useStoredConnectionHealth';

export interface ProviderPageData {
  readonly page: ProviderPageModel;
  /** The raw lists by section, for the copy-configuration action. */
  readonly configurationsBySection: Readonly<Record<string, readonly unknown[]>> | null;
  readonly isLoading: boolean;
  readonly error: unknown;
  readonly refetch: () => void;
  readonly models: ModelOptionsResult;
  readonly defaults: DefaultModelSaving;
  readonly connections: UseStoredConnectionHealthResult;
  readonly configurationIds: readonly string[];
  readonly canEdit: boolean;
  /** The server has answered what the caller may do. Until then `canEdit` is false and says nothing. */
  readonly rightsKnown: boolean;
  /** Set when "Add model" must be off, with the reason to show. */
  readonly addDisabled: boolean;
  /** The platform's public project: where a platform-level model lives. */
  readonly publicProjectId: string;
}

const SECTIONS_WITH_CATALOGUE = ['llm', 'embedding', 'image_generation', 'asr', 'tts'] as const;

function useEditRight(projectId: string): { readonly canEdit: boolean; readonly rightsKnown: boolean } {
  const query = usePermissionList(projectId, { query: { enabled: projectId !== '' } });
  const canEdit = useMemo(() => {
    const list = query.data?.data as Permission[] | undefined;
    return (list ?? []).some((entry) => entry.enabled && entry.name === PERMISSIONS.configuration.update);
  }, [query.data]);
  return { canEdit, rightsKnown: projectId === '' || !query.isPending };
}

export function useProviderPage(projectId: string): ProviderPageData {
  const { data, isLoading, error, refetch } = useConfigurationsBySection(projectId);
  const serverAllowsProjectLlms = useRuntimeCapabilities(projectId)?.allow_project_own_llms;
  const { publicProjectId, settled } = usePublicProjectScope();
  const isPublic = publicProjectId !== '' && publicProjectId === projectId;
  const { includeShared, canCreateConfiguration } = useMemo(
    () => computeProjectGating(isPublic, settled, serverAllowsProjectLlms),
    [isPublic, settled, serverAllowsProjectLlms],
  );
  const models = useModelOptions({ projectId, includeShared });
  const defaults = useDefaultModelSaving(projectId);
  const { canEdit, rightsKnown } = useEditRight(projectId);

  const configurationIds = useMemo(
    () => collectConfigurationIds((data ?? {}) as Record<string, Record<string, unknown>[]>),
    [data],
  );
  const connections = useStoredConnectionHealth(projectId, configurationIds);

  const page = useMemo((): ProviderPageModel => {
    if (data === null) return { providers: [], models: [] };
    const defaultValues: Partial<Record<Purpose, string>> = {};
    const capabilitiesByModel = new Map<string, readonly string[]>();
    const shadowedByModel = new Map<string, ShadowedBy>();
    for (const section of SECTIONS_WITH_CATALOGUE) {
      const catalogue = models.sectionData[section];
      defaultValues[section] = defaultValueOf(catalogue);
      for (const model of catalogue.items) {
        const keys = Object.entries(toCapabilityMap(model))
          .filter(([, on]) => on)
          .map(([key]) => key);
        capabilitiesByModel.set(`${model.name}<<>>${String(model.project_id)}`, keys);
      }
      for (const [key, mark] of shadowedByKey(catalogue.items)) shadowedByModel.set(key, mark);
    }
    return buildPageModel({
      configurationsBySection: data as unknown as Record<string, Record<string, unknown>[]>,
      projectId,
      publicProjectId,
      canEdit,
      health: connections.health,
      defaultValues,
      capabilitiesByModel,
      shadowedByModel,
    });
  }, [data, models.sectionData, projectId, publicProjectId, canEdit, connections.health]);

  return {
    page,
    configurationsBySection: data,
    // What the page offers depends on the caller's rights, so it is drawn once they are known: a person who may edit
    // must not see for a moment that they may not. A failed list is shown at once.
    isLoading: isLoading || (error === null && !rightsKnown),
    error,
    refetch,
    models,
    defaults,
    connections,
    configurationIds,
    canEdit,
    rightsKnown,
    addDisabled: !canCreateConfiguration,
    publicProjectId,
  };
}
