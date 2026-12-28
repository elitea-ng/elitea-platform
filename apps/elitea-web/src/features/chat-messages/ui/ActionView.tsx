/**
 * Ported from `apps/elitea-ui/src/components/Chat/ActionView.jsx` — renders
 * a single tool action in the streaming/complete view.
 *
 * Port of `apps/elitea-ui/src/components/Chat/ActionView.jsx`.
 */
import type { ErrorInfo, MouseEvent, ReactNode } from 'react';

import type { BlockedNotice as BlockedNoticeValue } from '@elitea/client-core/stream';
import { PureComponent, lazy, Suspense, useCallback, useMemo, useState } from 'react';

import Box from '@mui/material/Box';
import Collapse from '@mui/material/Collapse';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { convertJsonToString } from '@/shared/lib/json';
import { BaseModal } from '@/shared/ui/BaseModal';
import { BlockedNotice } from '@/shared/ui/BlockedNotice';

import { fanoutMemberPreview } from '../lib/fanoutMemberDetails';
import { buildActionMetaLine, resolveSemanticStepPresentation } from '../lib/stepCategory';
import { useTraceStepDetail } from '../model/traceStepDetail';
import { BudgetUsageLink, toolResultBudgetCode } from './error-trace/BudgetUsageLink';
import { PullRequestLink } from './PullRequestLink';
import { StepCategoryIcon } from './chat-box/StepCategoryIcon';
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
    readonly created_at?: unknown;
    readonly ended_at?: unknown;
    /** A pin rebuilt from a persisted trace row — see `ToolModalProps` (#951). */
    readonly traceStepId?: string;
    readonly traceMessageGroupId?: string;
  };
  /** Called when the action is clicked. */
  readonly onClick?: (() => void) | undefined;
  /** Whether the action is selected. */
  readonly isSelected?: boolean;
}

function errorWashSurface(theme: Theme): string {
  return `color-mix(in srgb, ${theme.vars.palette.role.danger} 10%, ${theme.vars.palette.role.elevated})`;
}

function normalizeCandidateOutput(raw: string): string {
  const trimmed = raw.trim();
  return trimmed.toLowerCase() === 'error' ? '' : trimmed;
}

/**
 * `ActionView` — renders a collapsible calm inline tool/context/skill row in
 * the timeline matching V3 mockups, with inline metadata + `View details`
 * link that lazy-mounts `ToolModal`.
 */
export function ActionView({ action, onClick, isSelected = false }: ActionViewProps): ReactNode {
  const [expanded, setExpanded] = useState(false);
  const [isModalOpen, setIsModalOpen] = useState(false);
  const isError = Boolean(action.isError || action.status === 'error');
  const formattedOutputs = useMemo(
    () => (action.toolOutputs === undefined ? undefined : convertJsonToString(action.toolOutputs)),
    [action.toolOutputs],
  );
  const cleanCandidate = normalizeCandidateOutput(action.content || formattedOutputs || '');
  const detail = useTraceStepDetail(
    action,
    (expanded || isError) && !isModalOpen && cleanCandidate === '' && action.traceStepId !== undefined,
  );
  const resolvedCandidate = cleanCandidate || normalizeCandidateOutput(detail?.output ?? '');
  const displayText =
    isError || action.status === 'processing'
      ? resolvedCandidate || fanoutMemberPreview(action.toolMeta, action.status, isError)
      : '';
  const expandedPreview = useMemo(() => {
    if (!expanded) return '';
    return resolvedCandidate || fanoutMemberPreview(action.toolMeta, action.status, isError);
  }, [action.status, action.toolMeta, expanded, isError, resolvedCandidate]);

  const presentation = resolveSemanticStepPresentation(action);
  const category = presentation.category;
  const categoryLabel = t(presentation.labelKey, presentation.labelDefault);
  const stepTitle = presentation.target;
  const metaLine = buildActionMetaLine(action, stepTitle, isError);

  const handleToggle = (): void => {
    onClick?.();
    setExpanded((prev) => !prev);
  };
  const handleOpenModal = (event: MouseEvent<HTMLButtonElement>): void => {
    event.stopPropagation();
    setIsModalOpen(true);
  };
  const handleClose = useCallback((): void => {
    setIsModalOpen(false);
  }, []);

  return (
    <>
      <Box
        data-testid="chat-tool-action"
        data-tool-action-name={action.name ?? ''}
        onClick={handleToggle}
        sx={(theme: Theme) => ({
          px: 1,
          py: 0.5,
          borderRadius: theme.vars.shape.radiusSm,
          border: isError
            ? `1px solid ${theme.vars.palette.role.danger}`
            : isSelected
              ? `1px solid ${theme.vars.palette.role.primary}`
              : '1px solid transparent',
          backgroundColor: isError
            ? errorWashSurface(theme)
            : isSelected
              ? theme.vars.palette.role.selected
              : 'transparent',
          cursor: 'pointer',
          overflow: 'hidden',
          transition: 'background-color 120ms ease, border-color 120ms ease',
          '&:hover': {
            backgroundColor: isError ? errorWashSurface(theme) : theme.vars.palette.role.hover,
          },
        })}
      >
        <Box
          component="button"
          type="button"
          aria-expanded={expanded}
          onClick={(event: MouseEvent<HTMLButtonElement>) => {
            event.stopPropagation();
            handleToggle();
          }}
          sx={{
            width: '100%',
            display: 'flex',
            alignItems: 'center',
            gap: 0.5,
            minWidth: 0,
            border: 'none',
            background: 'transparent',
            p: 0,
            textAlign: 'left',
            cursor: 'pointer',
          }}
        >
          <Box
            component="span"
            aria-hidden="true"
            sx={(theme: Theme) => ({
              display: 'inline-flex',
              alignItems: 'center',
              justifyContent: 'center',
              flexShrink: 0,
              color: theme.vars.palette.role.textMuted,
              transform: expanded ? 'rotate(90deg)' : 'rotate(0deg)',
              transition: 'transform 160ms ease',
            })}
          >
            <svg width={13} height={13} viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round">
              <polyline points="9 18 15 12 9 6" />
            </svg>
          </Box>
          <Typography
            variant="labelSmall"
            component="span"
            sx={(theme: Theme) => ({
              color: theme.vars.palette.role.textMuted,
              flexShrink: 0,
            })}
          >
            {categoryLabel}
          </Typography>
          <StepCategoryIcon category={category} />
          <Typography
            variant="labelSmall"
            component="span"
            sx={(theme: Theme) => ({
              color: isError ? theme.vars.palette.role.danger : theme.vars.palette.role.text,
              fontWeight: 600,
              minWidth: 0,
              overflow: 'hidden',
              textOverflow: 'ellipsis',
              whiteSpace: 'nowrap',
            })}
          >
            {stepTitle}
          </Typography>
        </Box>
        {displayText && !expanded && (
          <Typography
            variant="bodySmall"
            sx={(theme: Theme) => ({
              mt: 0.5,
              ml: 2,
              display: '-webkit-box',
              WebkitBoxOrient: 'vertical',
              WebkitLineClamp: 2,
              overflow: 'hidden',
              color: isError ? theme.vars.palette.role.danger : theme.vars.palette.role.textMuted,
              whiteSpace: 'pre-wrap',
              wordBreak: 'break-word',
            })}
          >
            {displayText}
          </Typography>
        )}
        <Collapse in={expanded} unmountOnExit>
          <Box
            data-testid="chat-tool-action-panel"
            onClick={(event) => event.stopPropagation()}
            sx={(theme: Theme) => ({
              mt: 0.5,
              ml: 2,
              px: 1.5,
              py: 1,
              borderRadius: theme.vars.shape.radiusSm,
              border: `1px solid ${theme.vars.palette.role.border}`,
              backgroundColor: theme.vars.palette.role.elevated,
              display: 'flex',
              flexDirection: 'column',
              gap: 0.5,
            })}
          >
            <Box sx={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 1 }}>
              <Typography
                variant="labelSmall"
                data-testid="chat-tool-action-meta"
                sx={(theme: Theme) => ({
                  color: isError ? theme.vars.palette.role.danger : theme.vars.palette.role.textMuted,
                  fontVariantNumeric: 'tabular-nums',
                  overflow: 'hidden',
                  textOverflow: 'ellipsis',
                  whiteSpace: 'nowrap',
                })}
              >
                {metaLine}
              </Typography>
              <Box
                component="button"
                type="button"
                data-testid="chat-tool-action-view-details"
                onClick={handleOpenModal}
                sx={(theme: Theme) => ({
                  border: 'none',
                  background: 'transparent',
                  p: 0,
                  cursor: 'pointer',
                  flexShrink: 0,
                  color: theme.vars.palette.role.textMuted,
                  fontFamily: theme.typography.fontFamily,
                  fontSize: theme.typography.labelSmall.fontSize,
                  fontWeight: 500,
                  '&:hover': {
                    color: theme.vars.palette.role.primaryText,
                    textDecoration: 'underline',
                  },
                })}
              >
                {t('features.chatMessages.viewDetails', 'View details')}
              </Box>
            </Box>
            {expandedPreview && (
              <Typography
                variant="bodySmall"
                data-testid="chat-tool-action-preview"
                sx={(theme: Theme) => ({
                  color: isError ? theme.vars.palette.role.danger : theme.vars.palette.role.text,
                  display: '-webkit-box',
                  WebkitBoxOrient: 'vertical',
                  WebkitLineClamp: 4,
                  overflow: 'hidden',
                  whiteSpace: 'pre-wrap',
                  wordBreak: 'break-word',
                })}
              >
                {expandedPreview}
              </Typography>
            )}
          </Box>
        </Collapse>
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
