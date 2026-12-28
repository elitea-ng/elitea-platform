/**
 * AI Providers: what the project can ask an AI to do, and with which service.
 *
 *  1. The defaults, on top: the model each kind of work uses.
 *  2. The providers (a service with an address and a key), each with the
 *     models it runs, where they come from, whether they work and what the
 *     caller may do about it.
 *  3. Add, remove and "how to call this project" as dialogs, so the page
 *     behind them stays where it was.
 *
 * The create and edit pages (`create-configuration`, `edit-configuration`)
 * belong to this page and send the person back to it with the saved row's id,
 * which opens its provider and scrolls to it.
 */
import { memo, useState, type ReactNode } from 'react';

import Button from '@mui/material/Button';
import Typography from '@mui/material/Typography';

import { aiConfigurationFeature } from '@/features/settings';
import { t } from '@/shared/i18n';
import { EmptyState } from '@/shared/ui/empty-state';
import { PageFrame } from '@/shared/ui/page-frame';

import { AIProvidersBody } from './AIProvidersBody';
import { AIProvidersHeader } from './AIProvidersHeader';
import { AIProvidersNotice } from './AIProvidersNotice';
import { useAIProvidersActions } from './useAIProvidersActions';

const { AddDialog, HowToCallDialog, RemoveDialog, useModelConfigurationLayer, useProviderPage, useUserApiUrl } = aiConfigurationFeature;

export interface AIConfigurationProps {
  /** Currently-selected project id — threaded down from the route. */
  projectId: string;
  /** The `?reveal=` search param: the id of the row that was just saved. */
  revealConfigurationId?: string;
}

function platformLevelReason(addDisabled: boolean): string | undefined {
  return addDisabled ? t('ai-configuration.addModelDisabled', 'This deployment keeps models at the platform level. Ask your administrator to add one.') : undefined;
}

function NewProjectEmpty({ addReason, onConnect }: { readonly addReason: string | undefined; readonly onConnect: () => void }): ReactNode {
  return (
    <EmptyState
      size="page"
      title={t('ai-providers.empty.title', 'No AI providers yet')}
      description={addReason ?? t('ai-providers.empty.text', 'Connect a provider such as OpenAI, Anthropic or your own server, then add the models it runs. Chats and agents need at least one chat model.')}
      actions={
        addReason === undefined ? (
          <Button variant="contained" onClick={onConnect} data-testid="empty-add">
            {t('ai-providers.empty.add', 'Connect a provider')}
          </Button>
        ) : undefined
      }
      data-testid="ai-providers-empty"
    />
  );
}

export const AIConfiguration = memo(function AIConfiguration({ projectId, revealConfigurationId }: AIConfigurationProps) {
  const data = useProviderPage(projectId);
  const { page, isLoading, error, connections } = data;
  const [howToOpen, setHowToOpen] = useState(false);
  const { actions, add, remove } = useAIProvidersActions({ projectId, saveDefault: data.defaults.handleDefaultChange, check: connections.revalidate });
  const { copyConfiguration } = useModelConfigurationLayer({
    projectId,
    userApiUrl: useUserApiUrl(),
    configurationsBySection: data.configurationsBySection as Record<string, unknown[]> | null,
  });
  const addReason = platformLevelReason(data.addDisabled);
  const ready = !isLoading && error === null;
  const empty = ready && page.providers.length === 0 && page.models.length === 0;

  return (
    <PageFrame>
      <AIProvidersHeader
        projectId={projectId}
        checking={connections.isChecking}
        canCheck={data.configurationIds.length > 0}
        addReason={addReason}
        onHowTo={() => setHowToOpen(true)}
        onCheck={connections.checkAll}
        onAdd={() => add.open('provider')}
      />
      <AIProvidersNotice error={error} onRetry={data.refetch} canEdit={data.canEdit} addDisabledReason={addReason} checkError={connections.checkError} />
      {isLoading ? (
        <Typography variant="bodyMedium" component="output" sx={{ color: 'role.textMuted' }}>
          {t('ai-configuration.section.loading', 'Loading...')}
        </Typography>
      ) : null}
      {empty ? <NewProjectEmpty addReason={addReason} onConnect={() => add.choose('ai_credentials')} /> : null}
      {ready && !empty ? <AIProvidersBody data={data} actions={actions} revealId={revealConfigurationId} /> : null}
      <AddDialog
        open={add.kind !== undefined}
        kind={add.kind ?? 'provider'}
        disabledReason={addReason}
        hasProviders={page.providers.length > 0}
        onChoose={add.choose}
        onClose={add.close}
      />
      <RemoveDialog target={remove.target} confirming={remove.confirming} error={remove.error} onConfirm={remove.confirm} onClose={remove.close} />
      <HowToCallDialog open={howToOpen} projectId={projectId} onCopy={copyConfiguration} onClose={() => setHowToOpen(false)} />
    </PageFrame>
  );
});
