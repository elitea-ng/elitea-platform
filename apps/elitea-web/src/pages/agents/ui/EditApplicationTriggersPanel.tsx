import type { ReactNode } from 'react';
import { useEffect, useMemo, useState } from 'react';

import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import {
  ThreadTargetLine,
  ThreadTargetSection,
  useThreadTargetForm,
  type ThreadTargetForm,
} from '@/entities/thread-target';
import type { PipelineInboundTrigger } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import { handleCopy } from '@/shared/lib/clipboard';
import { BasicAccordion } from '@/shared/ui/BasicAccordion';
import { SingleSelect } from '@/shared/ui/SingleSelect';

import {
  AGENT_WEBHOOK_MODES,
  agentWebhookModeOf,
  selectableAgentWebhookModes,
  useAgentWebhookTrigger,
  type AgentWebhookMode,
  type AgentWebhookTrigger,
} from '../lib/useAgentWebhookTrigger';
import type { VersionId } from '@elitea/client-core/ids';

const sectionSx: SxProps<Theme> = { display: 'flex', flexDirection: 'column', gap: '0.75rem' };
const actionsSx: SxProps<Theme> = { display: 'flex', flexWrap: 'wrap', gap: '0.5rem' };
const valueSx: SxProps<Theme> = {
  wordBreak: 'break-all',
  padding: '0.5rem',
  borderRadius: (theme: Theme) => theme.vars.shape.radiusMd,
  backgroundColor: 'background.default',
  color: 'text.secondary',
};

/** What a sender of each type must be configured with. The strings are the pipeline dialog's, by key. */
function modeHint(mode: AgentWebhookMode, settings?: AgentWebhookTrigger): string {
  switch (mode) {
    case 'github':
      return t(
        'pipelines.pipelineWebhookModal.modeGithubHint',
        'GitHub signs the request body with the secret and sends the digest in {{header}}. Configure that secret in the repository’s webhook settings; no Authorization header is sent or accepted.',
        { header: 'X-Hub-Signature-256' },
      );
    case 'gitlab':
      return t(
        'pipelines.pipelineWebhookModal.modeGitlabHint',
        'GitLab sends the secret token verbatim in {{header}}. Paste the secret into the webhook’s Secret token field in GitLab.',
        { header: 'X-Gitlab-Token' },
      );
    case 'gitlab_signing':
      return t(
        'pipelines.pipelineWebhookModal.modeGitlabSigningHint',
        'GitLab signs webhook-id, webhook-timestamp and the request body with the signing token and sends it in webhook-signature. Deliveries older than five minutes are refused.',
      );
    case 'custom':
      return t(
        'pipelines.pipelineWebhookModal.modeCustomHintWebhookToken',
        'The sender presents the secret itself, as an Authorization: Bearer header, as X-Elitea-Trigger-Token or X-Webhook-Token, or as a token query parameter.',
      );
    case 'custom_hmac':
      return t(
        'pages.agents.editApplication.triggers.modeCustomHmacHint',
        'The sender signs the request body with the secret and sends the hex digest in {{header}}. Rotating keeps this header.',
        { header: settings?.trigger?.signature_header ?? '' },
      );
  }
}

/**
 * What a person must know before wiring this agent to a sender: whose access
 * its toolkits use, that a payload is third-party text, which events start a
 * run, and whether the URL holder can change the instructions.
 */
function TriggerRisks({ trigger }: { readonly trigger: PipelineInboundTrigger | undefined }): ReactNode {
  const events = trigger?.events;
  return (
    <Box sx={sectionSx} data-testid="agent-trigger-risks">
      <Typography variant="bodySmall" color="text.secondary" data-testid="agent-trigger-access">
        {t(
          'pages.agents.editApplication.triggers.access',
          'Runs use this agent’s toolkits with the access of the person who created the trigger. A GitHub or GitLab payload can hold text that anyone wrote; the agent gets it as untrusted data.',
        )}
      </Typography>
      {trigger?.configured === true && (
        <Typography variant="bodySmall" color="text.secondary" data-testid="agent-trigger-events">
          {events === undefined || events.length === 0
            ? t('pages.agents.editApplication.triggers.eventsAll', 'Every event starts a run, except a GitHub ping.')
            : t('pages.agents.editApplication.triggers.eventsListed', 'Only these events start a run: {{events}}.', {
                events: events.join(', '),
              })}
        </Typography>
      )}
      {trigger?.configured === true && (
        <Typography
          variant="bodySmall"
          color={trigger.allow_variable_overrides === true ? 'warning.main' : 'text.secondary'}
          data-testid="agent-trigger-variables"
        >
          {trigger.allow_variable_overrides === true
            ? t(
                'pages.agents.editApplication.triggers.variablesOpen',
                'Anyone with this URL can change the agent’s variables, and so its instructions.',
              )
            : t(
                'pages.agents.editApplication.triggers.variablesClosed',
                'Callers cannot change the agent’s variables.',
              )}
        </Typography>
      )}
    </Box>
  );
}

interface TriggerState {
  readonly configured: boolean;
  readonly revoked: boolean;
  readonly live: boolean;
  readonly disabled: boolean;
  readonly modeChanged: boolean;
}

function triggerState(settings: AgentWebhookTrigger, isReadOnly: boolean, mode: AgentWebhookMode): TriggerState {
  const configured = settings.trigger?.configured === true;
  const revoked = configured && typeof settings.trigger?.revoked_at === 'string';
  return {
    configured,
    revoked,
    live: configured && !revoked,
    disabled: settings.isBusy || isReadOnly,
    modeChanged: configured && !revoked && mode !== agentWebhookModeOf(settings.trigger),
  };
}

function fullUrl(trigger: PipelineInboundTrigger | undefined): string {
  return trigger?.url === undefined ? '' : new URL(trigger.url, window.location.origin).toString();
}

interface TriggerActionsProps {
  readonly settings: AgentWebhookTrigger;
  readonly state: TriggerState;
  /** Creates or rotates the trigger, with the "Runs" choice when it changed. */
  readonly onRotate: () => void;
}

function TriggerActions({ settings, state, onRotate }: TriggerActionsProps): ReactNode {
  const { secret } = settings;
  return (
    <Box sx={actionsSx}>
      <Button
        variant="contained"
        size="small"
        disabled={state.disabled}
        onClick={onRotate}
        data-testid="agent-trigger-rotate"
      >
        {state.live
          ? t('pages.pipelines.editPipeline.triggers.trigger.rotate', 'Rotate')
          : t('pages.pipelines.editPipeline.triggers.trigger.create', 'Create trigger URL')}
      </Button>
      {state.live && secret === undefined && (
        <Button
          variant="outlined"
          size="small"
          disabled={state.disabled}
          onClick={() => void settings.reveal()}
          data-testid="agent-trigger-reveal"
        >
          {t('pipelines.pipelineWebhookModal.reveal', 'Reveal secret')}
        </Button>
      )}
      {secret !== undefined && (
        <Button
          variant="outlined"
          size="small"
          onClick={() => void handleCopy(secret)}
          data-testid="agent-trigger-copy"
        >
          {t('pages.pipelines.editPipeline.triggers.trigger.copy', 'Copy')}
        </Button>
      )}
      {secret !== undefined && (
        <Button variant="text" size="small" onClick={settings.hideSecret} data-testid="agent-trigger-hide">
          {t('pages.pipelines.editPipeline.triggers.trigger.hide', 'Hide')}
        </Button>
      )}
      {state.live && (
        <Button
          variant="outlined"
          color="error"
          size="small"
          disabled={state.disabled}
          onClick={() => void settings.revoke()}
          data-testid="agent-trigger-revoke"
        >
          {t('pages.pipelines.editPipeline.triggers.trigger.revoke', 'Revoke')}
        </Button>
      )}
    </Box>
  );
}

/**
 * The rotate button's action (ADR-0045 decision 9): with a changed "Runs"
 * choice it sends the target, and a refusal of it shows on its field; else
 * the rotation it always was.
 */
function rotateAction(settings: AgentWebhookTrigger, form: ThreadTargetForm, mode: AgentWebhookMode): () => void {
  return () => {
    if (!form.changed) {
      void settings.rotate(mode);
      return;
    }
    const pending = form.pending();
    if (pending.kind !== 'body') return;
    void form.submit(() => settings.rotateTarget(mode, pending.body));
  };
}

/** A changed "Runs" choice on a live trigger: applying it rotates the credential, as a change of type does. */
function TargetPending({ show }: { readonly show: boolean }): ReactNode {
  if (!show) return null;
  return (
    <Typography variant="bodySmall" color="text.secondary" data-testid="agent-trigger-target-pending">
      {t(
        'pipelines.pipelineWebhookModal.targetPending',
        'Applying this target rotates the credential: the current secret stops working and the sender has to be given the new one.',
      )}
    </Typography>
  );
}

interface TriggerBodyProps {
  readonly projectId: string | undefined;
  readonly settings: AgentWebhookTrigger;
  readonly isReadOnly: boolean;
}

function TriggerBody({ projectId, settings, isReadOnly }: TriggerBodyProps): ReactNode {
  const storedMode = agentWebhookModeOf(settings.trigger);
  const form = useThreadTargetForm(true, settings.trigger, 'agent');
  const [mode, setMode] = useState<AgentWebhookMode>(storedMode);
  // A rotate answers with the stored mode; the selection follows it.
  useEffect(() => setMode(storedMode), [storedMode]);
  const state = triggerState(settings, isReadOnly, mode);
  const lastUsed = settings.trigger?.last_used_at;
  const modeOptions = useMemo(
    () => selectableAgentWebhookModes(storedMode).map((option) => ({ label: option.label, value: option.value })),
    [storedMode],
  );

  return (
    <Box sx={sectionSx} data-testid="agent-trigger-card">
      <Typography variant="bodyMedium" color="text.secondary">
        {t(
          'pages.agents.editApplication.triggers.description',
          'An external system starts this agent by calling this URL with its secret. The body’s `input`, or else the payload, is the message.',
        )}
      </Typography>
      {settings.error !== undefined && (
        <Typography variant="bodySmall" color="error" data-testid="agent-triggers-error">
          {t('pages.pipelines.editPipeline.triggers.error', 'That change could not be saved. Try again.')}
        </Typography>
      )}
      <SingleSelect
        id="agent-trigger-mode"
        label={t('pipelines.pipelineWebhookModal.modeLabel', 'Webhook type')}
        value={mode}
        options={modeOptions}
        onChange={(value) => setMode(AGENT_WEBHOOK_MODES.find((option) => option.value === value)?.value ?? 'custom')}
        disabled={state.disabled}
      />
      <Typography variant="bodySmall" color="text.secondary" data-testid="agent-trigger-mode-hint">
        {modeHint(mode, settings)}
      </Typography>
      <TriggerRisks trigger={settings.trigger} />
      <ThreadTargetSection projectId={projectId} {...form.section} disabled={state.disabled} />
      <TargetPending show={state.live && form.changed} />
      {state.modeChanged && (
        <Typography variant="bodySmall" color="text.secondary" data-testid="agent-trigger-mode-pending">
          {t(
            'pipelines.pipelineWebhookModal.modePending',
            'Applying this type rotates the credential: the current secret stops working and the sender has to be given the new one.',
          )}
        </Typography>
      )}
      {!state.configured && (
        <Typography variant="bodyMedium" data-testid="agent-trigger-absent">
          {t('pages.agents.editApplication.triggers.absent', 'This agent has no trigger URL.')}
        </Typography>
      )}
      {state.configured && (
        <Typography variant="bodySmall" sx={valueSx} data-testid="agent-trigger-url">
          {fullUrl(settings.trigger)}
        </Typography>
      )}
      {state.live && <ThreadTargetLine projectId={projectId} target={settings.trigger} testId="agent-trigger-thread" />}
      {settings.secret !== undefined && (
        <Typography variant="bodySmall" sx={valueSx} data-testid="agent-trigger-secret">
          {settings.secret}
        </Typography>
      )}
      {state.revoked && (
        <Typography variant="bodySmall" color="error" data-testid="agent-trigger-revoked">
          {t(
            'pages.pipelines.editPipeline.triggers.trigger.revoked',
            'This trigger is revoked and refuses every call.',
          )}
        </Typography>
      )}
      {state.live && typeof lastUsed === 'string' && (
        <Typography variant="bodySmall" color="text.secondary" data-testid="agent-trigger-last-used">
          {t('pages.pipelines.editPipeline.triggers.trigger.lastUsed', 'Last called: {{when}}', {
            when: new Date(lastUsed).toLocaleString(),
          })}
        </Typography>
      )}
      <TriggerActions settings={settings} state={state} onRotate={rotateAction(settings, form, mode)} />
    </Box>
  );
}

export interface EditApplicationTriggersPanelProps {
  readonly projectId: string | undefined;
  readonly versionId: VersionId | undefined;
  readonly isReadOnly: boolean;
}

/**
 * "Triggers" — the agent's inbound webhook (legacy issue 6656), the agent
 * twin of the pipeline editor's "Triggers & schedules" section.
 *
 * An agent version has the trigger only. The schedule stays a pipeline
 * facility: an agent answers a message, and a cron has none to give it.
 *
 * The credential is shown only after a create, a rotate or an explicit
 * reveal, and is never part of the read that populates this section. The
 * reveal carries the write permission on the server, so a view-only member
 * cannot copy a working credential. A change of type rotates the credential,
 * because the server writes the type on the rotate route and nowhere else.
 *
 * The section renders nothing until the version is resolved: a "create"
 * button for a version id the page does not have could not work.
 */
export function EditApplicationTriggersPanel({
  projectId,
  versionId,
  isReadOnly,
}: EditApplicationTriggersPanelProps): ReactNode {
  const settings = useAgentWebhookTrigger(projectId, versionId);
  const items = useMemo(
    () => [
      {
        title: t('pages.agents.editApplication.triggers.title', 'Triggers'),
        // Keyed by the version: the panel stays mounted when the editor
        // switches versions, and the selected mode must not carry over.
        content: <TriggerBody key={versionId} projectId={projectId} settings={settings} isReadOnly={isReadOnly} />,
      },
    ],
    [settings, isReadOnly, versionId, projectId],
  );
  if (projectId === undefined || versionId === undefined) return null;
  return <BasicAccordion items={items} data-testid="edit-application-triggers-panel" />;
}
