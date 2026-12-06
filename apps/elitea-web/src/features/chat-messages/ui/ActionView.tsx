/**
 * Ported from `apps/elitea-ui/src/components/Chat/ActionView.jsx` — renders
 * a single tool action in the streaming/complete view.
 *
 * Port of `apps/elitea-ui/src/components/Chat/ActionView.jsx`.
 */
import type { ErrorInfo, ReactNode } from 'react';

import type { BlockedNotice as BlockedNoticeValue } from '@elitea/client-core/stream';
import { PureComponent, lazy, Suspense, useCallback, useMemo, useState } from 'react';

import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { convertJsonToString } from '@/shared/lib/json';
import { BaseModal } from '@/shared/ui/BaseModal';
import { BlockedNotice } from '@/shared/ui/BlockedNotice';

import { fanoutMemberPreview } from '../lib/fanoutMemberDetails';
import { BudgetUsageLink, toolResultBudgetCode } from './error-trace/BudgetUsageLink';
import { PullRequestLink } from './PullRequestLink';
import type { Theme } from '@mui/material/styles';

const LazyToolModal = lazy(() => import('./ToolModal').then((module) => ({ default: module.ToolModal })));

interface ToolModalErrorBoundaryProps {
  readonly onClose: () => void;
  readonly children: ReactNode;
}
interface ToolModalErrorBoundaryState {
  readonly hasError: boolean;
}

export class ToolModalErrorBoundary extends PureComponent<ToolModalErrorBoundaryProps, ToolModalErrorBoundaryState> {
  override state: ToolModalErrorBoundaryState = { hasError: false };

  static getDerivedStateFromError(): ToolModalErrorBoundaryState {
    return { hasError: true };
  }

  override componentDidCatch(_error: Error, _info: ErrorInfo): void {
    // Graceful degradation below; keeps the parent chat message list intact if the lazy modal chunk fails.
  }

  private handleClose = (): void => {
    this.setState({ hasError: false });
    this.props.onClose();
  };

  override render(): ReactNode {
    if (this.state.hasError) {
      return (
        <BaseModal
          open
          variant="simple"
          title={t('chatMessages.toolModal.loadErrorTitle', 'Failed to load tool details')}
          onClose={this.handleClose}
          content={
            <Typography
              variant="bodyMedium"
              sx={{ color: (theme: Theme) => theme.vars.palette.role.text }}
            >
              {t(
                'chatMessages.toolModal.loadErrorMessage',
                'Tool execution details could not be loaded. Please reload the page and try again.',
              )}
            </Typography>
          }
        />
      );
    }
    return this.props.children;
  }
}

/** @public Props for `ActionView`. */
export interface ActionViewProps {
  /** The action data to render. */
  readonly action: {
    readonly type?: string;
    readonly name?: string;
    readonly content?: string;
    readonly toolInputs?: unknown;
    readonly toolOutputs?: unknown;
    /**
     * A chunked tool output (#956) whose chunks did not all arrive, or whose
     * assembly did not match the digest its producer stamped. The row says so
     * rather than presenting a prefix as the result.
     */
    readonly toolOutputPartial?: boolean;
    readonly toolMeta?: Record<string, unknown>;
    readonly isError?: boolean;
    readonly status?: string;
    readonly timestamp?: string;
    /** A control refused this call (ADR-0058 E6.3): its blocked notice. */
    readonly blockedNotice?: BlockedNoticeValue | undefined;
    /** A pin rebuilt from a persisted trace row — see `ToolModalProps` (#951). */
    readonly traceStepId?: number;
    readonly traceMessageGroupId?: number;
  };
  /** Called when the action is clicked. */
  readonly onClick?: (() => void) | undefined;
  /** Whether the action is selected. */
  readonly isSelected?: boolean;
}

function statusToneColor(theme: Theme, status: string | undefined, isError: boolean): string {
  if (isError) return theme.vars.palette.role.danger;
  if (status === 'complete') return theme.vars.palette.role.success;
  if (status === 'processing' || status === 'running') return theme.vars.palette.role.signal;
  return theme.vars.palette.role.textMuted;
}

function errorWashSurface(theme: Theme): string {
  return `color-mix(in srgb, ${theme.vars.palette.role.danger} 10%, ${theme.vars.palette.role.elevated})`;
}

/**
 * `ActionView` — renders a single tool action (thinking step, tool call,
 * or LLM response) in the streaming or completed state. Clicking it opens
 * a `ToolModal` with that action's full input/output detail.
 */
export function ActionView({ action, onClick, isSelected = false }: ActionViewProps): ReactNode {
  const [isModalOpen, setIsModalOpen] = useState(false);
  const isError = Boolean(action.isError || action.status === 'error');
  const formattedOutputs = useMemo(
    () => (action.toolOutputs === undefined ? undefined : convertJsonToString(action.toolOutputs)),
    [action.toolOutputs],
  );
  const displayText =
    action.content ||
    formattedOutputs ||
    fanoutMemberPreview(action.toolMeta, action.status, isError);

  const handleClick = (): void => {
    onClick?.();
    setIsModalOpen(true);
  };
  const handleClose = useCallback((): void => {
    setIsModalOpen(false);
  }, []);

  return (
    <>
      <Box
        // The only handle a browser test has on a tool INVOCATION row. The
        // row's text is the tool name, which also appears in the answer text
        // beside it, so `getByText` cannot tell "the runtime ran a tool" from
        // "the model mentioned one" (measured: the toolkit journeys' mock
        // quotes the tool result in the reply). `data-tool-action-name`
        // carries the name so the assertion names one row rather than
        // matching whichever row happens to contain the string.
        data-testid="chat-tool-action"
        data-tool-action-name={action.name ?? ''}
        onClick={handleClick}
        sx={(theme: Theme) => ({
          px: 1.5,
          py: 1,
          mb: 0.5,
          borderRadius: theme.vars.shape.radiusMd,
          border: `1px solid ${
            isError
              ? theme.vars.palette.role.danger
              : isSelected
                ? theme.vars.palette.role.primary
                : theme.vars.palette.role.border
          }`,
          backgroundColor: isError
            ? errorWashSurface(theme)
            : isSelected
              ? theme.vars.palette.role.selected
              : theme.vars.palette.role.elevated,
          cursor: 'pointer',
          fontFamily: theme.typography.fontFamilyMono,
          fontSize: theme.typography.bodySmall.fontSize,
          overflow: 'hidden',
          transition: 'background-color 120ms ease, border-color 120ms ease',
          '&:hover': {
            backgroundColor: isError ? errorWashSurface(theme) : theme.vars.palette.role.hover,
            borderColor: isError ? theme.vars.palette.role.danger : theme.vars.palette.role.borderStrong,
          },
        })}
      >
        <Box sx={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 1, mb: 0.5 }}>
          <Typography
            variant="labelSmall"
            sx={(theme: Theme) => ({
              color: isError ? theme.vars.palette.role.danger : theme.vars.palette.role.signal,
              fontWeight: 600,
              minWidth: 0,
              overflow: 'hidden',
              textOverflow: 'ellipsis',
              whiteSpace: 'nowrap',
            })}
          >
            {action.name || action.type || 'Action'}
          </Typography>
          {action.status && (
            <Typography
              variant="labelSmall"
              component="span"
              sx={(theme: Theme) => ({
                flexShrink: 0,
                px: 1,
                borderRadius: theme.vars.shape.radiusPill,
                border: `1px solid ${theme.vars.palette.role.border}`,
                backgroundColor: theme.vars.palette.role.surface,
                color: statusToneColor(theme, action.status, isError),
              })}
            >
              {action.status}
            </Typography>
          )}
        </Box>
        <Typography
          variant="bodySmall"
          sx={(theme: Theme) => ({
            // Clamped rather than free-flowing since a reasoning model's row
            // holds its ENTIRE chain of thought (`lib/chatStreamReasoning.ts`),
            // which is hundreds of lines and would bury the answer under its
            // own preview. Clamping, not scrolling: a scroll region inside a
            // click-to-open row swallows the page's own wheel events, and the
            // full text is one click away in the `ToolModal` this row opens.
            display: '-webkit-box',
            WebkitBoxOrient: 'vertical',
            WebkitLineClamp: 8,
            overflow: 'hidden',
            color: theme.vars.palette.role.textMuted,
            whiteSpace: 'pre-wrap',
            wordBreak: 'break-word',
          })}
        >
          {displayText || '...'}
        </Typography>
        {action.toolOutputPartial ? (
          // Said on the ROW, not only in the modal: the preview above is a
          // prefix that ends mid-document and otherwise reads exactly like a
          // complete small result.
          <Typography
            data-testid="chat-tool-action-partial-output"
            variant="bodySmall"
            sx={(theme: Theme) => ({ display: 'block', mt: 0.5, color: theme.vars.palette.role.warning, fontWeight: 600 })}
          >
            {t('chatMessages.actionView.partialOutput', 'Partial output — some of this result did not arrive.')}
          </Typography>
        ) : null}
        {/* A tool denied by policy, a rejected approval or an egress refusal
            shows its blocked notice at the call (ADR-0058 E6.3). */}
        <BlockedNotice notice={action.blockedNotice} />
        {/* A metered tool the budget refused (#1238) links to Usage exactly as
            a refused model call does. */}
        {isError ? <BudgetUsageLink code={toolResultBudgetCode(formattedOutputs)} /> : null}
        {/* A cloud thread's pull request (ADR-0034 decision 10) links to the forge. */}
        {isError ? null : <PullRequestLink name={action.name} output={formattedOutputs} />}
      </Box>
      {isModalOpen ? (
        <ToolModalErrorBoundary onClose={handleClose}>
          <Suspense fallback={null}>
            <LazyToolModal
              open={isModalOpen}
              onClose={handleClose}
              toolAction={action}
            />
          </Suspense>
        </ToolModalErrorBoundary>
      ) : null}
    </>
  );
}
