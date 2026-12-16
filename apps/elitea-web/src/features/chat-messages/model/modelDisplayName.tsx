/**
 * The name a thinking step shows for its model (issue 3913).
 *
 * A step carries the model's raw id (`toolMeta.ls_model_name`, the catalogue
 * alias the run used). The transcript shows the catalogue's `display_name`
 * for it, and the raw id when the catalogue has none or is not loaded.
 *
 * Same shape as `traceStepDetail.tsx`: the provider sits where the project id
 * is known (`ChatMessageList`) and reads the project's model catalogue (the
 * `['models', projectId]` query the chat's model picker shares); a row reads
 * the resolved name from context. With no provider above it, or no query
 * client (a bare render of the transcript, a story), the row shows the raw id.
 */
import type { ReactNode } from 'react';
import { createContext, useContext, useMemo } from 'react';

import { QueryClientContext } from '@tanstack/react-query';

import { useListModelsQuery } from '@/shared/api/configurationsApi';

type DisplayNames = ReadonlyMap<string, string>;

const ModelDisplayNameContext = createContext<DisplayNames | undefined>(undefined);

/** @public Props for {@link ModelDisplayNameProvider}. */
export interface ModelDisplayNameProviderProps {
  readonly projectId?: string | undefined;
  readonly children: ReactNode;
}

/** Lets every thinking step underneath name its model by the catalogue's display name. */
export function ModelDisplayNameProvider({ projectId, children }: ModelDisplayNameProviderProps): ReactNode {
  // Whether there is a client never changes for a mounted tree, so the
  // transcript under it keeps its identity when the project id arrives.
  const client = useContext(QueryClientContext);
  if (client === undefined) return children;
  return <CatalogueNames projectId={projectId}>{children}</CatalogueNames>;
}

function CatalogueNames({ projectId, children }: ModelDisplayNameProviderProps): ReactNode {
  const enabled = projectId !== undefined && projectId !== '';
  const { data } = useListModelsQuery({ projectId: projectId ?? '', include_shared: true }, { enabled });
  const names = useMemo<DisplayNames>(() => {
    const map = new Map<string, string>();
    for (const model of data?.items ?? []) {
      const display = model.display_name?.trim();
      if (model.name && display) map.set(model.name, display);
    }
    return map;
  }, [data?.items]);
  return <ModelDisplayNameContext value={names}>{children}</ModelDisplayNameContext>;
}

/** The model's display name, the raw id without one, or `undefined` when there is no model. */
export function useModelDisplayName(modelId: string | undefined): string | undefined {
  const names = useContext(ModelDisplayNameContext);
  const id = modelId?.trim();
  if (!id) return undefined;
  return names?.get(id) ?? id;
}
