/**
 * What the AI Providers page does when a row asks for something: open the
 * editor, open the create page narrowed to what is being added, make a model
 * the default, and remove a model or a provider (with the server's refusal
 * kept for the dialog).
 */
import { useCallback, useMemo, useState, type ComponentProps } from 'react';

import { useNavigate } from '@tanstack/react-router';

import { useDeleteConfiguration } from '@/features/credentials';
import { aiConfigurationFeature } from '@/features/settings';
import { t } from '@/shared/i18n';
import { serverErrorMessage } from '@/shared/api/serverErrorMessage';

const { useConfigurationNavigation, AddDialog, ProviderList, RemoveDialog } = aiConfigurationFeature;

/** The shapes the page's parts agree on, read from the parts themselves. */
export type PageActions = ComponentProps<typeof ProviderList>['actions'];
type AddChoice = Parameters<ComponentProps<typeof AddDialog>['onChoose']>[0];
type AddKind = ComponentProps<typeof AddDialog>['kind'];
type RemoveTarget = NonNullable<ComponentProps<typeof RemoveDialog>['target']>;

export interface AIProvidersActions {
  readonly actions: PageActions;
  readonly add: { readonly kind: AddKind | undefined; readonly choose: (choice: AddChoice) => void; readonly close: () => void; readonly open: (kind: AddKind) => void };
  readonly remove: {
    readonly target: RemoveTarget | undefined;
    readonly confirming: boolean;
    readonly error: string | undefined;
    readonly confirm: () => void;
    readonly close: () => void;
  };
}

interface Inputs {
  readonly projectId: string;
  readonly saveDefault: (section: string) => (value: string) => void;
  readonly check: (id: string) => void;
}

export function useAIProvidersActions({ projectId, saveDefault, check }: Inputs): AIProvidersActions {
  const navigate = useNavigate();
  const { navigateToConfiguration } = useConfigurationNavigation();
  const [addKind, setAddKind] = useState<AddKind | undefined>(undefined);
  const [target, setTarget] = useState<RemoveTarget | undefined>(undefined);
  const [removeError, setRemoveError] = useState<string | undefined>(undefined);
  const deleteConfiguration = useDeleteConfiguration();

  const choose = useCallback(
    (choice: AddChoice) => {
      setAddKind(undefined);
      void navigate({
        to: '/settings/create-configuration',
        search: { from: 'model-configuration', section: choice },
        state: {
          routeStack: [
            { breadCrumb: 'AI Configuration', pagePath: '/settings/model-configuration' },
            { breadCrumb: 'New Configuration', pagePath: '/settings/create-configuration' },
          ],
        } as Record<string, unknown>,
      });
    },
    [navigate],
  );

  const closeRemove = useCallback(() => {
    setTarget(undefined);
    setRemoveError(undefined);
  }, []);

  const confirmRemove = useCallback(() => {
    if (target === undefined) return;
    const configId = target.kind === 'model' ? target.row.id : target.group.provider?.id;
    if (configId === undefined) return;
    setRemoveError(undefined);
    deleteConfiguration.mutate(
      { projectId, configId },
      {
        onSuccess: closeRemove,
        onError: (error) => setRemoveError(serverErrorMessage(error, t('ai-providers.remove.failed', 'It could not be removed. Try again.'))),
      },
    );
  }, [target, deleteConfiguration, projectId, closeRemove]);

  const actions = useMemo<PageActions>(
    () => ({
      editModel: (row) => navigateToConfiguration(row.id),
      editProvider: (row) => navigateToConfiguration(row.id),
      check,
      setDefault: (row) => saveDefault(row.purpose)(`${row.modelName}<<>>${row.ownerProjectId}`),
      removeModel: (row) => setTarget({ kind: 'model', row }),
      removeProvider: (group) => setTarget({ kind: 'provider', group }),
      openAdd: setAddKind,
    }),
    [navigateToConfiguration, check, saveDefault],
  );

  return {
    actions,
    add: { kind: addKind, choose, close: () => setAddKind(undefined), open: setAddKind },
    remove: { target, confirming: deleteConfiguration.isPending, error: removeError, confirm: confirmRemove, close: closeRemove },
  };
}
