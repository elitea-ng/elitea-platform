/**
 * The parts the governed agent pages share (ADR-0039, issue 4133): the
 * project and state filters, the list with its loading, empty, off, refused
 * and failed states, the row actions, and the confirmation every action goes
 * through. The pages are `./AgentIdentities.tsx`, `./CredentialGrants.tsx`
 * and `./AgentMandates.tsx`.
 */
import { useState, type ReactNode, type SubmitEvent } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import LinearProgress from '@mui/material/LinearProgress';
import MenuItem from '@mui/material/MenuItem';
import Stack from '@mui/material/Stack';
import TextField from '@mui/material/TextField';
import Tooltip from '@mui/material/Tooltip';
import Typography from '@mui/material/Typography';

import { serverErrorMessage } from '@/shared/api/serverErrorMessage';
import { t } from '@/shared/i18n';
import { BaseModal } from '@/shared/ui/BaseModal/BaseModal';
import { GridTable, GridTableBody, GridTableHeader, GridTableRow, type GridTableColumn } from '@/shared/ui/grid-table';
import { StatusChip } from '@/shared/ui/status-chip';
import { ShortIds } from '@/shared/ui/IdText';

import {
  GOVERNANCE_LIST_LIMIT,
  governanceFailure,
  type GovernanceAction,
  type GovernanceFilter,
} from './api/adminAgentGovernanceApi';
import { useAdminWriteControl } from './adminWriteAccess';
import {
  governanceActionLabel,
  governanceActions,
  governanceStateLabel,
  governanceStateTone,
  ownProposalReason,
  objectIdText,
} from './agentGovernanceModel';

/* ── filters ───────────────────────────────────────────────────────────── */

export interface GovernanceFiltersProps {
  /** The page's test id stem. */
  readonly stem: string;
  readonly filter: GovernanceFilter;
  readonly states: readonly string[];
  /** The list needs a project: an empty project is refused, not "all". */
  readonly projectRequired?: boolean;
  readonly onChange: (filter: GovernanceFilter) => void;
}

export function GovernanceFilters({ stem, filter, states, projectRequired = false, onChange }: GovernanceFiltersProps): ReactNode {
  const [project, setProject] = useState(filter.projectId === undefined ? '' : String(filter.projectId));
  const projectId = objectIdText(project);
  const invalid = project.trim() !== '' && projectId === undefined;
  const submit = (event: SubmitEvent): void => {
    event.preventDefault();
    if (!invalid) onChange({ ...filter, projectId });
  };
  return (
    <Box component="form" onSubmit={submit} sx={{ display: 'flex', flexWrap: 'wrap', alignItems: 'flex-start', gap: 1.5 }}>
      <TextField
        size="small"
        value={project}
        error={invalid}
        required={projectRequired}
        label={t('pages.admin.agentGovernance.filter.project', 'Project id')}
        helperText={invalid ? t('pages.admin.agentGovernance.filter.projectInvalid', 'Enter a project number.') : undefined}
        onChange={(event) => setProject(event.target.value)}
        slotProps={{ htmlInput: { inputMode: 'numeric', 'data-testid': `${stem}-filter-project` } }}
      />
      <TextField
        select
        size="small"
        value={filter.state}
        sx={{ minWidth: '12rem' }}
        label={t('pages.admin.agentGovernance.filter.state', 'State')}
        // The typed project goes with it, so the list is never for another project than the field shows.
        onChange={(event) => onChange({ projectId: invalid ? filter.projectId : projectId, state: event.target.value })}
        slotProps={{ select: { displayEmpty: true }, inputLabel: { shrink: true }, htmlInput: { 'data-testid': `${stem}-filter-state` } }}
      >
        <MenuItem value="">{t('pages.admin.agentGovernance.filter.anyState', 'Any state')}</MenuItem>
        {states.map((state) => (
          <MenuItem key={state} value={state}>
            {governanceStateLabel(state)}
          </MenuItem>
        ))}
      </TextField>
      <Button type="submit" variant="secondary" disabled={invalid} data-testid={`${stem}-filter-show`}>
        {t('pages.admin.agentGovernance.filter.show', 'Show')}
      </Button>
    </Box>
  );
}

/* ── list ──────────────────────────────────────────────────────────────── */

/** What the list needs of a query. */
interface ListQuery<Row> {
  readonly data: readonly Row[] | undefined;
  readonly error: Error | null;
  readonly isLoading: boolean;
}

export interface GovernanceListProps<Row> {
  readonly stem: string;
  readonly label: string;
  readonly query: ListQuery<Row>;
  readonly columns: readonly GridTableColumn<Row>[];
  readonly emptyMessage: string;
  /** Who may read this list, for a caller the server refused. */
  readonly forbiddenMessage: string;
}

function ListFailure({ stem, error, forbiddenMessage }: { readonly stem: string; readonly error: Error; readonly forbiddenMessage: string }): ReactNode {
  switch (governanceFailure(error)) {
    case 'off':
      return (
        <Alert severity="info" data-testid={`${stem}-off`}>
          {t('pages.admin.agentGovernance.off', 'Credential governance is not enabled on this deployment. An operator turns it on in the deployment settings.')}
        </Alert>
      );
    case 'forbidden':
      return (
        <Alert severity="warning" data-testid={`${stem}-forbidden`}>
          {forbiddenMessage}
        </Alert>
      );
    case 'error':
    case undefined:
      return (
        <Alert severity="error" data-testid={`${stem}-error`}>
          {serverErrorMessage(error, t('pages.admin.agentGovernance.loadError', 'The list could not be loaded.'))}
        </Alert>
      );
  }
}

export function GovernanceList<Row extends { readonly id: string }>({
  stem,
  label,
  query,
  columns,
  emptyMessage,
  forbiddenMessage,
}: GovernanceListProps<Row>): ReactNode {
  if (query.isLoading) return <LinearProgress aria-label={label} data-testid={`${stem}-loading`} />;
  if (query.error !== null) return <ListFailure stem={stem} error={query.error} forbiddenMessage={forbiddenMessage} />;
  // Not asked yet (a list that needs a project first): the page says what to do.
  if (query.data === undefined) return null;
  const rows = query.data;
  const template = columns.map((column) => column.width ?? '1fr').join(' ');
  return (
    <>
      {rows.length < GOVERNANCE_LIST_LIMIT ? null : (
        <Alert severity="info" data-testid={`${stem}-limit`}>
          {t('pages.admin.agentGovernance.limit', 'Only the newest {{limit}} records are shown. Filter by project or state to see the others.', {
            limit: GOVERNANCE_LIST_LIMIT,
          })}
        </Alert>
      )}
      <Box component="section" tabIndex={0} aria-label={label} sx={{ overflowX: 'auto', flexShrink: 0 }}>
        <GridTable isEmpty={rows.length === 0} emptyMessage={emptyMessage} data-testid={rows.length === 0 ? `${stem}-empty` : `${stem}-table`}>
          <GridTableHeader columns={columns} gridTemplateColumns={template} />
          <GridTableBody>
            {rows.map((row) => (
              <GridTableRow key={row.id} row={row} columns={columns} gridTemplateColumns={template} data-testid={`${stem}-row-${row.id}`} />
            ))}
          </GridTableBody>
        </GridTable>
      </Box>
    </>
  );
}

/* ── cells ─────────────────────────────────────────────────────────────── */

/** Lines of text in one cell: the first in body text, the others muted. Empty lines are left out. */
export function GovernanceLines({ lines }: { readonly lines: readonly string[] }): ReactNode {
  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', minWidth: 0 }}>
      {lines
        .filter((line) => line !== '')
        .map((line, index) => (
          <Typography
            key={`${index}:${line}`}
            component="span"
            variant={index === 0 ? 'bodyMedium' : 'bodySmall'}
            sx={{ overflowWrap: 'anywhere', color: index === 0 ? 'role.text' : 'role.textMuted' }}
          >
            <ShortIds text={line} />
          </Typography>
        ))}
    </Box>
  );
}

export function GovernanceStateChip({ state }: { readonly state: string }): ReactNode {
  return <StatusChip variant="chip" tone={governanceStateTone(state)} label={governanceStateLabel(state)} />;
}

/** Who proposed and who approved, as user ids: the records carry no names. */
export function GovernancePeople({ proposer, approver }: { readonly proposer: string; readonly approver: string | null }): ReactNode {
  return (
    <GovernanceLines
      lines={[
        t('pages.admin.agentGovernance.proposedBy', 'Proposed by user {{user}}', { user: proposer }),
        approver === null ? '' : t('pages.admin.agentGovernance.approvedBy', 'Approved by user {{user}}', { user: approver }),
      ]}
    />
  );
}

export interface GovernanceRowActionsProps {
  readonly stem: string;
  readonly id: string;
  readonly state: string;
  /** The user id that proposed the record: that person may not approve it. */
  readonly proposer: string;
  /** Offers Re-pin first (a binding whose definition changed). */
  readonly repin?: boolean;
  readonly onAction: (action: GovernanceAction) => void;
}

export function GovernanceRowActions({ stem, id, state, proposer, repin = false, onAction }: GovernanceRowActionsProps): ReactNode {
  const control = useAdminWriteControl();
  const own = ownProposalReason(proposer);
  const actions: readonly GovernanceAction[] = [...(repin ? (['repin'] as const) : []), ...governanceActions(state)];
  return (
    <Box sx={{ display: 'flex', flexWrap: 'wrap', justifyContent: 'flex-end', gap: 1 }}>
      {actions.map((action) => {
        const reason = control.reason ?? (action === 'approve' ? own : undefined);
        return (
          <Tooltip key={action} title={reason ?? ''}>
            <span>
              <Button
                size="small"
                variant={action === 'revoke' ? 'alarm' : 'secondary'}
                disabled={reason !== undefined}
                onClick={() => onAction(action)}
                data-testid={`${stem}-${action}-${id}`}
              >
                {governanceActionLabel(action)}
              </Button>
            </span>
          </Tooltip>
        );
      })}
    </Box>
  );
}

/**
 * A choice list is cut at the most rows one call returns: says so, or nothing.
 */
export function choiceLimitNote(count: number): string | undefined {
  return count < GOVERNANCE_LIST_LIMIT
    ? undefined
    : t('pages.admin.agentGovernance.choiceLimit', 'Only the newest {{limit}} are listed.', { limit: GOVERNANCE_LIST_LIMIT });
}

/* ── confirmation ──────────────────────────────────────────────────────── */

export interface GovernanceConfirmProps {
  readonly stem: string;
  readonly action: GovernanceAction;
  readonly title: string;
  /** What the action does, and what it does not undo. */
  readonly body: string;
  /** The record, one line each: all that an approver decides on. */
  readonly target: readonly string[];
  readonly busy: boolean;
  readonly error: Error | null;
  readonly onClose: () => void;
  readonly onConfirm: () => void;
}

export function GovernanceConfirm({ stem, action, title, body, target, busy, error, onClose, onConfirm }: GovernanceConfirmProps): ReactNode {
  return (
    <BaseModal
      open
      data-testid={`${stem}-confirm`}
      title={title}
      // Open until the answer is in: a refusal must not go unseen.
      onClose={() => {
        if (!busy) onClose();
      }}
      header={{ closeDisabled: busy }}
      onConfirm={onConfirm}
      actions={{ confirmText: governanceActionLabel(action), alarm: action === 'revoke' || action === 'suspend', confirming: busy }}
      content={
        <Stack spacing={2} sx={{ pt: 2 }}>
          <Typography variant="bodyMedium">{body}</Typography>
          <GovernanceLines lines={target} />
          {error === null ? null : (
            <Alert severity="error" data-testid={`${stem}-confirm-error`}>
              {serverErrorMessage(error, t('pages.admin.agentGovernance.actionError', 'The change was not made.'))}
            </Alert>
          )}
        </Stack>
      }
    />
  );
}
