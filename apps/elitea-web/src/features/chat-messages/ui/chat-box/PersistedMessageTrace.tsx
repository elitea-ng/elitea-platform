import { lazy, Suspense, useState, type ReactNode } from 'react';
import Box from '@mui/material/Box';
import type { Theme } from '@mui/material/styles';
import Typography from '@mui/material/Typography';
import { useGetMessageTrace, useListMessageTraces } from '@/shared/api/generated/chat/chat';
import type { MessageTraceStep, MessageTraceStepDetail } from '@/shared/api/generated/model';
import { BaseBtn } from '@/shared/ui/BaseBtn';
import { BasicAccordion } from '@/shared/ui/BasicAccordion';
import { t } from '@/shared/i18n';
import { CodeDebugTraceArtifact } from '@/shared/ui/CodeDebugArtifact';
import { calmPlainPreSx } from './CalmActivity.styles';
import { wireId } from '@elitea/client-core/ids';

const LazyToolModal = lazy(() => import('../ToolModal').then((module) => ({ default: module.ToolModal })));

interface TraceReference {
  readonly projectId: string;
  readonly conversationId: string;
  readonly messageGroupId: number;
  readonly steps: readonly MessageTraceStep[];
  readonly failed: boolean;
}

function readReference(value: unknown): TraceReference | undefined {
  if (typeof value !== 'object' || value === null) return undefined;
  const row = value as Partial<TraceReference>;
  if (typeof row.projectId !== 'string' || typeof row.conversationId !== 'string' || !Number.isSafeInteger(row.messageGroupId) || !Array.isArray(row.steps)) return undefined;
  return row as TraceReference;
}

const traceWellSx = (theme: Theme) => ({
  p: 1,
  borderRadius: theme.vars.shape.radiusSm,
  border: `1px solid ${theme.vars.palette.role.border}`,
  backgroundColor: theme.vars.palette.role.surface,
  color: theme.vars.palette.role.text,
  fontFamily: theme.typography.fontFamilyMono,
  whiteSpace: 'pre-wrap' as const,
  overflowWrap: 'anywhere' as const,
  overflowX: 'auto' as const,
});

const outerTraceSlotSx = {
  root: { width: '100%' },
  accordion: (theme: Theme) => ({
    background: 'transparent',
    width: '100%',
    borderBottom: `1px solid ${theme.vars.palette.role.border}`,
    pb: 1,
    '&.Mui-expanded': { margin: 0 },
  }),
  summary: (theme: Theme) => ({
    width: 'fit-content',
    minHeight: '1.75rem',
    '&.Mui-expanded': { minHeight: '1.75rem' },
    borderRadius: theme.vars.shape.radiusPill,
    px: 1.5,
    py: 0.5,
    backgroundColor: theme.vars.palette.role.surface,
    border: `1px solid ${theme.vars.palette.role.border}`,
    transition: 'background-color 120ms ease, border-color 120ms ease',
    '&:hover': {
      backgroundColor: theme.vars.palette.role.hover,
      borderColor: theme.vars.palette.role.borderStrong,
    },
  }),
  title: (theme: Theme) => ({ color: theme.vars.palette.role.textMuted, fontWeight: 500 }),
  details: (theme: Theme) => ({
    pt: 1,
    pb: 1,
    pl: 2,
    pr: 1,
    ml: 1.5,
    mt: 1,
    borderLeft: `2px solid ${theme.vars.palette.role.border}`,
    display: 'flex',
    flexDirection: 'column',
    gap: 1,
  }),
} as const;

const stepSlotSx = (isError: boolean) => ({
  root: { width: '100%' },
  accordion: (theme: Theme) => ({
    width: '100%',
    backgroundColor: theme.vars.palette.role.elevated,
    border: `1px solid ${isError ? theme.vars.palette.role.danger : theme.vars.palette.role.border}`,
    borderRadius: theme.vars.shape.radiusMd,
    '&.Mui-expanded': { margin: 0 },
  }),
  summary: { px: 1.5, py: 0.5 },
  title: (theme: Theme) => ({
    color: isError ? theme.vars.palette.role.danger : theme.vars.palette.role.text,
    fontWeight: 500,
  }),
  details: { px: 1.5, pb: 1.5, pt: 0.5 },
});

function TraceDetail({
  detail,
  stepName,
  onOpenModal,
}: {
  readonly detail: MessageTraceStepDetail;
  readonly stepName: string;
  readonly onOpenModal: () => void;
}): ReactNode {
  const hasIo = detail.tool_inputs != null || detail.tool_output != null;
  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', gap: 1, whiteSpace: 'pre-wrap', overflowWrap: 'anywhere' }}>
      {detail.tool_inputs != null && (
        <Typography component="pre" variant="bodySmall" sx={traceWellSx}>
          {JSON.stringify(detail.tool_inputs, null, 2)}
        </Typography>
      )}
      {detail.tool_output != null && (
        <Typography component="pre" variant="bodySmall" sx={traceWellSx}>
          {detail.tool_output}
        </Typography>
      )}
      {detail.thinking && (
        <Typography component="pre" variant="bodySmall" sx={calmPlainPreSx}>
          {detail.thinking}
        </Typography>
      )}
      {detail.text && (
        <Typography variant="bodySmall" sx={(theme: Theme) => ({ color: theme.vars.palette.role.text })}>
          {detail.text}
        </Typography>
      )}
      {hasIo && (
        <Box sx={{ display: 'flex', justifyContent: 'flex-end' }}>
          <BaseBtn
            size="small"
            variant="text"
            aria-label={t('features.chatMessages.viewDetailsFor', 'View details for {{name}}', { name: stepName })}
            onClick={onOpenModal}
          >
            {t('features.chatMessages.viewDetails', 'View details')}
          </BaseBtn>
        </Box>
      )}
    </Box>
  );
}

function traceStepName(step: MessageTraceStep): string {
  if (step.tool_name) return step.tool_name;
  const metadata = step.attrs?.['response_metadata'];
  if (typeof metadata === 'object' && metadata !== null && 'tool_name' in metadata
    && typeof metadata.tool_name === 'string' && metadata.tool_name.trim()) return metadata.tool_name;
  return step.model_name ?? step.kind;
}

function StepDetail({ reference, step }: { readonly reference: TraceReference; readonly step: MessageTraceStep }): ReactNode {
  const [modalOpen, setModalOpen] = useState(false);
  const detail = useGetMessageTrace(reference.projectId, step.id, { message_group_id: reference.messageGroupId });
  const data = detail.data?.data as MessageTraceStepDetail | undefined;
  const stepName = traceStepName(step);
  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', gap: 1 }}>
      {detail.isFetching && (
        <Typography component="output" variant="bodySmall" sx={(theme: Theme) => ({ color: theme.vars.palette.role.textMuted })}>
          {t('common.loading', 'Loading...')}
        </Typography>
      )}
      {detail.isError && (
        <Box role="alert" sx={(theme: Theme) => ({ display: 'flex', alignItems: 'center', gap: 1, color: theme.vars.palette.role.danger })}>
          <Typography variant="bodySmall">{t('features.chatMessages.traceReadFailed', 'Execution details could not be loaded.')}</Typography>
          <BaseBtn size="small" variant="secondary" onClick={() => { void detail.refetch(); }}>
            {t('common.retry', 'Retry')}
          </BaseBtn>
        </Box>
      )}
      {data && <TraceDetail detail={data} stepName={stepName} onOpenModal={() => setModalOpen(true)} />}
      {modalOpen && data && (
        <Suspense fallback={null}>
          <LazyToolModal
            open={modalOpen}
            onClose={() => setModalOpen(false)}
            toolAction={{
              name: stepName,
              type: step.kind,
              status: step.is_error ? 'error' : 'complete',
              isError: Boolean(step.is_error),
              toolInputs: data.tool_inputs,
              toolOutputs: data.tool_output,
              traceStepId: step.id,
              traceMessageGroupId: reference.messageGroupId,
            }}
          />
        </Suspense>
      )}
      {data?.id === step.id && data.message_group_id === reference.messageGroupId && (
        <CodeDebugTraceArtifact
          attrs={data.attrs}
          projectId={reference.projectId}
          scopeKey={JSON.stringify([reference.conversationId, reference.messageGroupId, data.id])}
        />
      )}
    </Box>
  );
}

function stepTitle(step: MessageTraceStep): string {
  return [step.parent_agent_name, traceStepName(step), step.is_error ? t('common.error', 'Error') : undefined].filter(Boolean).join(' · ');
}

/**
 * The steps of one answer. A single step is shown as it is, under its name —
 * a second fold inside "Execution details" would only hide the one thing there
 * is; several steps each fold, their detail fetched when opened.
 */
function TracePanel({ reference }: { readonly reference: TraceReference }): ReactNode {
  const [selected, setSelected] = useState<MessageTraceStep>();
  const summary = useListMessageTraces(reference.projectId, wireId(reference.conversationId), { message_group_ids: String(reference.messageGroupId) }, { query: { enabled: false } });
  const listing = summary.data?.data as { rows?: MessageTraceStep[] } | undefined;
  const steps = listing?.rows ?? reference.steps;
  const only = steps.length === 1 ? steps[0] : undefined;
  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', gap: 1 }}>
      {reference.failed && !summary.isSuccess && (
        <Box role="alert" sx={(theme: Theme) => ({ display: 'flex', alignItems: 'center', gap: 1, color: theme.vars.palette.role.danger })}>
          <Typography variant="bodySmall">{t('features.chatMessages.traceReadFailed', 'Execution details could not be loaded.')}</Typography>
          <BaseBtn size="small" variant="secondary" onClick={() => { void summary.refetch(); }} disabled={summary.isFetching}>
            {t('common.retry', 'Retry')}
          </BaseBtn>
        </Box>
      )}
      {only !== undefined ? (
        <Box
          data-testid="trace-single-step"
          sx={(theme: Theme) => ({
            p: 1.5,
            borderRadius: theme.vars.shape.radiusMd,
            border: `1px solid ${only.is_error ? theme.vars.palette.role.danger : theme.vars.palette.role.border}`,
            backgroundColor: theme.vars.palette.role.elevated,
          })}
        >
          <Typography
            variant="labelSmall"
            component="div"
            sx={(theme: Theme) => ({
              color: only.is_error ? theme.vars.palette.role.danger : theme.vars.palette.role.textMuted,
              mb: 1,
            })}
          >
            {stepTitle(only)}
          </Typography>
          <StepDetail reference={reference} step={only} />
        </Box>
      ) : steps.map((step) => (
        <BasicAccordion
          key={step.id}
          uppercase={false}
          expanded={selected?.id === step.id}
          onChange={(_event, expanded) => { setSelected(expanded ? step : undefined); }}
          slotSx={stepSlotSx(Boolean(step.is_error))}
          items={[{
            title: stepTitle(step),
            content: selected?.id === step.id ? <StepDetail reference={reference} step={step} /> : null,
          }]}
        />
      ))}
    </Box>
  );
}

export function PersistedMessageTrace({ value }: { readonly value: unknown }): ReactNode {
  const reference = readReference(value);
  if (!reference || (!reference.failed && reference.steps.length === 0)) return null;
  return <PersistedTraceFold reference={reference} />;
}

/** "Execution details", folded; its steps mount (and fetch) only once it is opened. */
function PersistedTraceFold({ reference }: { readonly reference: TraceReference }): ReactNode {
  const [open, setOpen] = useState(false);
  return (
    <BasicAccordion
      uppercase={false}
      expanded={open}
      onChange={(_event, expanded) => { setOpen(expanded); }}
      slotSx={outerTraceSlotSx}
      items={[{
        title: t('features.chatMessages.executionDetails', 'Execution details'),
        content: open ? <TracePanel reference={reference} /> : null,
      }]}
    />
  );
}
