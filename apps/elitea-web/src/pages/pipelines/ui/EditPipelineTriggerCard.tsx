import type { ReactNode } from 'react';
import { useCallback, useEffect, useMemo, useState } from 'react';

import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import { ThreadTargetLine } from '@/entities/thread-target';
import { t } from '@/shared/i18n';
import type { PipelineInboundTrigger, PipelineInboundTriggerModeRequest } from '@/shared/api/generated/model';
import { handleCopy } from '@/shared/lib/clipboard';
import { SingleSelect } from '@/shared/ui/SingleSelect';

import {
  selectableWebhookTypes,
  webhookRotateRequest,
  webhookTypeFromValue,
  webhookTypeHelp,
  webhookTypeOf,
  type PipelineWebhookType,
} from '../lib/pipelineWebhookType';

import { LastRunOutcome } from './LastRunOutcome';

const rowSx: SxProps<Theme> = { display: 'flex', flexDirection: 'column', gap: '0.5rem' };
const actionsSx: SxProps<Theme> = { display: 'flex', flexWrap: 'wrap', gap: '0.5rem' };
const urlSx: SxProps<Theme> = {
  wordBreak: 'break-all',
  padding: '0.5rem',
  borderRadius: (theme: Theme) => theme.vars.shape.radiusMd,
  backgroundColor: 'role.bg',
  color: 'role.textMuted',
};

/** What the card may offer, decided once so the JSX below reads as a layout. */
interface TriggerState {
  readonly configured: boolean;
  readonly revoked: boolean;
  readonly live: boolean;
  readonly showing: boolean;
  readonly disabled: boolean;
}

function triggerState(props: EditPipelineTriggerCardProps): TriggerState {
  const configured = props.trigger?.configured === true;
  const revoked = configured && typeof props.trigger?.revoked_at === 'string';
  return {
    configured,
    revoked,
    live: configured && !revoked,
    showing: props.secretUrl !== undefined,
    disabled: props.isBusy || props.isReadOnly,
  };
}

interface WebhookTypeSectionProps {
  readonly type: PipelineWebhookType;
  readonly storedType: PipelineWebhookType;
  readonly signatureHeader: string | undefined;
  readonly live: boolean;
  readonly disabled: boolean;
  readonly onChange: (type: PipelineWebhookType) => void;
}

/** The webhook type choice (issue 3782), the help for what that type's sender must send, and the rotate warning once it differs from the stored one. */
function WebhookTypeSection({ type, storedType, signatureHeader, live, disabled, onChange }: WebhookTypeSectionProps): ReactNode {
  const options = useMemo(() => selectableWebhookTypes(storedType), [storedType]);
  return (
    <>
      <SingleSelect
        id="pipeline-trigger-type"
        label={t('pipelines.pipelineWebhookModal.modeLabel', 'Webhook type')}
        value={type}
        options={options}
        onChange={(value) => onChange(webhookTypeFromValue(value))}
        disabled={disabled}
      />
      <Typography variant="bodySmall" color="role.textMuted" data-testid="pipeline-trigger-type-help">
        {webhookTypeHelp(type, signatureHeader)}
      </Typography>
      {live && type !== storedType && (
        <Typography variant="bodySmall" color="role.textMuted" data-testid="pipeline-trigger-type-pending">
          {t(
            'pipelines.pipelineWebhookModal.modePending',
            'Applying this type rotates the credential: the current secret stops working and the sender has to be given the new one.',
          )}
        </Typography>
      )}
    </>
  );
}

export interface EditPipelineTriggerCardProps {
  /** The project: a `workspace_thread` target links to its thread's conversation. */
  readonly projectId?: string | undefined;
  readonly trigger: PipelineInboundTrigger | undefined;
  readonly secretUrl: string | undefined;
  readonly isBusy: boolean;
  readonly isReadOnly: boolean;
  /** `mode`: the webhook type to write; absent keeps the stored one. */
  readonly onRotate: (mode?: PipelineInboundTriggerModeRequest) => void;
  readonly onReveal: () => void;
  readonly onRevoke: () => void;
  readonly onHideSecret: () => void;
}

/** The buttons, split out to keep both this file and the card inside the §3.5 complexity budget. */
function TriggerActions(props: EditPipelineTriggerCardProps & { readonly state: TriggerState; readonly onRotateAs: () => void }): ReactNode {
  const { state, secretUrl, onRotateAs, onReveal, onRevoke, onHideSecret } = props;
  const onCopy = useCallback(() => {
    if (secretUrl !== undefined) void handleCopy(secretUrl);
  }, [secretUrl]);

  return (
    <Box sx={actionsSx}>
      <Button variant="contained" size="small" disabled={state.disabled} onClick={onRotateAs} data-testid="pipeline-trigger-rotate">
        {state.live
          ? t('pages.pipelines.editPipeline.triggers.trigger.rotate', 'Rotate')
          : t('pages.pipelines.editPipeline.triggers.trigger.create', 'Create trigger URL')}
      </Button>
      {state.live && !state.showing && (
        <Button variant="outlined" size="small" disabled={state.disabled} onClick={onReveal} data-testid="pipeline-trigger-reveal">
          {t('pages.pipelines.editPipeline.triggers.trigger.reveal', 'Show secret URL')}
        </Button>
      )}
      {state.showing && (
        <Button variant="outlined" size="small" onClick={onCopy} data-testid="pipeline-trigger-copy">
          {t('pages.pipelines.editPipeline.triggers.trigger.copy', 'Copy')}
        </Button>
      )}
      {state.showing && (
        <Button variant="text" size="small" onClick={onHideSecret} data-testid="pipeline-trigger-hide">
          {t('pages.pipelines.editPipeline.triggers.trigger.hide', 'Hide')}
        </Button>
      )}
      {state.live && (
        <Button variant="outlined" color="error" size="small" disabled={state.disabled} onClick={onRevoke} data-testid="pipeline-trigger-revoke">
          {t('pages.pipelines.editPipeline.triggers.trigger.revoke', 'Revoke')}
        </Button>
      )}
    </Box>
  );
}

/**
 * The inbound trigger — issue 192, in the pipeline's own settings.
 *
 * ## What is shown, and what is deliberately NOT
 *
 * The URL WITHOUT the credential is always visible. The credential appears
 * only after an explicit "Show secret URL" or a rotate, because the read that
 * populates this card on every open must not carry one: it would then sit in
 * the query cache and in any HAR a person exports, and a view-only member
 * would be able to copy a working webhook URL for a pipeline they cannot
 * edit. The two are separate operations on the backend for exactly that
 * reason, with the WRITE permission on the revealing one.
 *
 * ## A revoked trigger is shown as revoked, not as absent
 *
 * The row survives revocation on the server so that "was this live last
 * Tuesday" has an answer. Rendering it as "no trigger" would throw that away
 * at the last step, and would tell a person who has just revoked one that
 * nothing ever existed.
 */
export function EditPipelineTriggerCard(props: EditPipelineTriggerCardProps): ReactNode {
  const { trigger, secretUrl } = props;
  const state = triggerState(props);
  const lastUsed = trigger?.last_used_at;
  const storedType = webhookTypeOf(trigger);
  const [type, setType] = useState<PipelineWebhookType>(storedType);
  // A rotate answers with the stored type; the selection follows it.
  useEffect(() => setType(storedType), [storedType]);
  const { onRotate } = props;
  const onRotateAs = useCallback(() => onRotate(webhookRotateRequest(trigger, type)), [onRotate, trigger, type]);

  return (
    <Box sx={rowSx} data-testid="pipeline-trigger-card">
      <Typography variant="bodyMedium" color="role.textMuted">
        {t(
          'pages.pipelines.editPipeline.triggers.trigger.description',
          'An external system can start this pipeline version by calling this URL with its secret.',
        )}
      </Typography>

      {!state.configured && (
        <Typography variant="bodyMedium" data-testid="pipeline-trigger-absent">
          {t('pages.pipelines.editPipeline.triggers.trigger.absent', 'This pipeline has no trigger URL.')}
        </Typography>
      )}

      <WebhookTypeSection type={type} storedType={storedType} signatureHeader={trigger?.signature_header} live={state.live} disabled={state.disabled} onChange={setType} />

      {state.configured && (
        <Typography variant="bodySmall" sx={urlSx} data-testid="pipeline-trigger-url">
          {secretUrl ?? trigger?.url ?? ''}
        </Typography>
      )}

      <ThreadTargetLine projectId={props.projectId} target={trigger} testId="pipeline-trigger-thread" />

      {state.revoked && (
        <Typography variant="bodySmall" color="error" data-testid="pipeline-trigger-revoked">
          {t('pages.pipelines.editPipeline.triggers.trigger.revoked', 'This trigger is revoked and refuses every call.')}
        </Typography>
      )}

      {state.live && typeof lastUsed === 'string' && (
        <Typography variant="bodySmall" color="role.textMuted" data-testid="pipeline-trigger-last-used">
          {t('pages.pipelines.editPipeline.triggers.trigger.lastUsed', 'Last called: {{when}}', {
            when: new Date(lastUsed).toLocaleString(),
          })}
        </Typography>
      )}

      {state.configured && <LastRunOutcome projectId={props.projectId} fields={trigger} testId="pipeline-trigger-last-run" />}

      <TriggerActions {...props} state={state} onRotateAs={onRotateAs} />
    </Box>
  );
}
