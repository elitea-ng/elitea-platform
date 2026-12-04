/**
 * Ported from `apps/elitea-ui/src/components/Chat/ActionView.jsx` — renders
 * a single tool action in the streaming/complete view.
 *
 * Port of `apps/elitea-ui/src/components/Chat/ActionView.jsx`.
 */
import type { ErrorInfo, ReactNode } from 'react';
import { PureComponent, lazy, Suspense, useCallback, useMemo, useState } from 'react';

import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { convertJsonToString } from '@/shared/lib/json';
import { BaseModal } from '@/shared/ui/BaseModal';

import { fanoutMemberPreview } from '../lib/fanoutMemberDetails';
import { classifyStepCategory, extractSemanticTarget, type SemanticStepCategory } from '../lib/stepCategory';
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
    /** A pin rebuilt from a persisted trace row — see `ToolModalProps` (#951). */
    readonly traceStepId?: number;
    readonly traceMessageGroupId?: number;
  };
  /** Called when the action is clicked. */
  readonly onClick?: (() => void) | undefined;
  /** Whether the action is selected. */
  readonly isSelected?: boolean;
}

function errorWashSurface(theme: Theme): string {
  return `color-mix(in srgb, ${theme.vars.palette.role.danger} 10%, ${theme.vars.palette.role.elevated})`;
}

function semanticCategoryLabel(category: SemanticStepCategory): string {
  switch (category) {
    case 'context':
      return t('features.chatMessages.stepCategory.context', 'Loaded project context:');
    case 'skill':
      return t('features.chatMessages.stepCategory.skill', 'Loaded skill:');
    case 'mcp':
      return t('features.chatMessages.stepCategory.mcp', 'MCP call:');
    case 'toolkit':
    default:
      return t('features.chatMessages.stepCategory.toolkit', 'Toolkit call:');
  }
}

/**
 * `ActionView` — renders a calm borderless inline tool/context/skill row in the
 * timeline. Clicking opens `ToolModal` with full split INPUT | OUTPUT detail.
 */
export function ActionView({ action, onClick, isSelected = false }: ActionViewProps): ReactNode {
  const [isModalOpen, setIsModalOpen] = useState(false);
  const isError = Boolean(action.isError || action.status === 'error');
  const formattedOutputs = useMemo(
    () => (action.toolOutputs === undefined ? undefined : convertJsonToString(action.toolOutputs)),
    [action.toolOutputs],
  );
  const displayText =
    isError || action.status === 'processing'
      ? action.content || formattedOutputs || fanoutMemberPreview(action.toolMeta, action.status, isError)
      : '';

  const category = classifyStepCategory(action);
  const categoryLabel = semanticCategoryLabel(category);
  const stepTitle = extractSemanticTarget(action);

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
        data-testid="chat-tool-action"
        data-tool-action-name={action.name ?? ''}
        onClick={handleClick}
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
        <Box sx={{ display: 'flex', alignItems: 'center', gap: 0.5, minWidth: 0 }}>
          <Box
            component="span"
            aria-hidden="true"
            sx={(theme: Theme) => ({
              display: 'inline-flex',
              alignItems: 'center',
              justifyContent: 'center',
              flexShrink: 0,
              color: theme.vars.palette.role.textMuted,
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
        {displayText && (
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
