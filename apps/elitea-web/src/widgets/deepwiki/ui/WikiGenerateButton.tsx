/**
 * The Generate split button (issue 3989): in the header over a wiki, and
 * the no-wiki hero's one primary action.
 *
 *   [ Generate wiki | ▾ ]        ▾ → Planner (Agentic | Clustering)
 *                                    Skip tests
 *                                    2 of 5 generation slots free
 *
 * The primary is "Generate wiki", or "Regenerate" when a wiki exists (the
 * regenerate is confirmed first), and becomes Stop while a run is active.
 * With no slot free it is disabled, and says why.
 *
 * SLOTS LIVE ONLY IN THE POPOVER, as a sentence. The legacy "5/5" chip was
 * read as page progress; a bare N/M is not shown anywhere.
 */
import { useId, useState } from 'react';

import ArrowDropDownIcon from '@mui/icons-material/ArrowDropDown';
import AutoAwesomeOutlinedIcon from '@mui/icons-material/AutoAwesomeOutlined';
import StopCircleOutlinedIcon from '@mui/icons-material/StopCircleOutlined';
import Box from '@mui/material/Box';
import FormControlLabel from '@mui/material/FormControlLabel';
import IconButton from '@mui/material/IconButton';
import Popover from '@mui/material/Popover';
import type { SxProps, Theme } from '@mui/material/styles';
import ToggleButton from '@mui/material/ToggleButton';
import ToggleButtonGroup from '@mui/material/ToggleButtonGroup';
import Tooltip from '@mui/material/Tooltip';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { BaseBtn } from '@/shared/ui/BaseBtn';
import { BaseModal } from '@/shared/ui/BaseModal';
import { BaseSwitch } from '@/shared/ui/BaseSwitch';

import type { GenerationRun, PlannerMode } from '../model/useGenerationRun';

export interface WikiGenerateButtonProps {
  readonly run: GenerationRun;
  /** Phones: the primary is an icon. */
  readonly compact: boolean;
  /** The no-wiki hero's one primary action, rather than a header button. */
  readonly prominent?: boolean | undefined;
}

const groupSx: SxProps<Theme> = { display: 'inline-flex', alignItems: 'center' };
const popoverSx: SxProps<Theme> = { display: 'flex', flexDirection: 'column', gap: 1.5, padding: 2, maxWidth: '20rem' };

/** "2 of 5 generation slots free", or a word that the count is on its way. */
function slotsSentence(slots: GenerationRun['slots']): string {
  if (slots === undefined) return t('deepwiki.slots.checking', 'Checking slots…');
  return t('deepwiki.slots.free', '{{free}} of {{total}} generation slots free', {
    free: String(slots.free),
    total: String(slots.total),
  });
}

/** Why Generate cannot start now, or null when it can. */
function blockedReason(run: GenerationRun): string | null {
  if (!run.canStart) return t('deepwiki.generate.noSlotFree', 'All generation slots are busy');
  return null;
}

function primaryLabel(run: GenerationRun): string {
  if (run.hasWiki === true) return t('deepwiki.generate.regenerate', 'Regenerate');
  return t('deepwiki.generate.start', 'Generate wiki');
}

function StopPrimary({ run, compact }: WikiGenerateButtonProps): React.JSX.Element {
  const label = t('deepwiki.generate.stop', 'Stop generation');
  const common = { onClick: () => void run.stop(), 'data-testid': 'wiki-generate-stop' };
  return compact ? (
    <IconButton color="tertiary" aria-label={label} disabled={run.stopping} {...common}>
      <StopCircleOutlinedIcon fontSize="small" />
    </IconButton>
  ) : (
    <BaseBtn variant="alarm" size="small" loading={run.stopping} {...common}>
      {label}
    </BaseBtn>
  );
}

function StartPrimary({ run, compact, prominent, reasonId }: WikiGenerateButtonProps & { readonly reasonId: string }) {
  const label = primaryLabel(run);
  const reason = blockedReason(run);
  const disabled = reason !== null || run.hasWiki === undefined;
  const common = {
    onClick: run.request,
    disabled,
    'aria-describedby': reason === null ? undefined : reasonId,
    'data-testid': 'wiki-generate',
  };
  const button = compact ? (
    <IconButton color="tertiary" aria-label={label} {...common}>
      <AutoAwesomeOutlinedIcon fontSize="small" />
    </IconButton>
  ) : (
    <BaseBtn variant={prominent === true ? 'elitea' : 'tertiary'} size={prominent === true ? 'medium' : 'small'} {...common}>
      {label}
    </BaseBtn>
  );
  return (
    <Tooltip title={reason ?? ''}>
      {/* A disabled button fires no events; the span carries the tooltip. */}
      <span>{button}</span>
    </Tooltip>
  );
}

function Options({ run, reasonId }: { readonly run: GenerationRun; readonly reasonId: string }): React.JSX.Element {
  const reason = blockedReason(run);
  return (
    <Box sx={popoverSx} data-testid="wiki-generate-popover">
      <ToggleButtonGroup
        exclusive
        size="small"
        value={run.planner}
        disabled={run.running}
        onChange={(_event, value: PlannerMode | null) => {
          if (value !== null) run.setPlanner(value);
        }}
        aria-label={t('deepwiki.generate.planner', 'Planner')}
        data-testid="wiki-generate-planner"
      >
        <ToggleButton value="deepagents">{t('deepwiki.generate.plannerAgentic', 'Agentic')}</ToggleButton>
        <ToggleButton value="cluster">{t('deepwiki.generate.plannerCluster', 'Clustering')}</ToggleButton>
      </ToggleButtonGroup>
      {run.planner === 'cluster' ? (
        <FormControlLabel
          control={
            <BaseSwitch
              checked={run.excludeTests}
              disabled={run.running}
              onChange={(_event, value) => {
                run.setExcludeTests(value);
              }}
              data-testid="wiki-generate-skip-tests"
            />
          }
          label={t('deepwiki.generate.excludeTests', 'Skip tests')}
        />
      ) : null}
      <Typography variant="bodySmall" sx={{ color: 'role.textMuted' }} data-testid="wiki-slots">
        {slotsSentence(run.slots)}
      </Typography>
      {reason === null ? null : (
        <Typography id={reasonId} variant="bodySmall" sx={{ color: 'role.warning' }} data-testid="wiki-generate-blocked">
          {reason}
        </Typography>
      )}
    </Box>
  );
}

export function WikiGenerateButton({ run, compact, prominent }: WikiGenerateButtonProps): React.JSX.Element | null {
  const [anchor, setAnchor] = useState<HTMLElement | null>(null);
  const reasonId = useId();
  if (!run.available) return null;
  return (
    <Box sx={groupSx}>
      {run.running ? <StopPrimary run={run} compact={compact} /> : <StartPrimary run={run} compact={compact} prominent={prominent} reasonId={reasonId} />}
      <IconButton
        color="tertiary"
        aria-label={t('deepwiki.generate.options', 'Generation options')}
        aria-haspopup="dialog"
        aria-expanded={anchor !== null}
        onClick={(event) => {
          setAnchor(event.currentTarget);
        }}
        data-testid="wiki-generate-options"
      >
        <ArrowDropDownIcon fontSize="small" />
      </IconButton>
      <Popover
        open={anchor !== null}
        anchorEl={anchor}
        onClose={() => {
          setAnchor(null);
        }}
        anchorOrigin={{ vertical: 'bottom', horizontal: 'right' }}
        transformOrigin={{ vertical: 'top', horizontal: 'right' }}
      >
        <Options run={run} reasonId={reasonId} />
      </Popover>
    </Box>
  );
}

/** The regenerate confirmation, for every Generate in the workspace (header, hero, Retry). */
export function GenerationConfirm({ run }: { readonly run: GenerationRun }): React.JSX.Element {
  return (
    <BaseModal
      open={run.confirmOpen}
      onClose={run.cancelConfirm}
      title={t('deepwiki.generate.confirmTitle', 'Generate wiki documentation?')}
      content={
        <Typography variant="bodyMedium">
          {t('deepwiki.generate.confirmBody', 'This regenerates all wiki documentation from the repository. It may take several minutes.')}
        </Typography>
      }
      actions={{
        node: (
          <>
            <BaseBtn variant="secondary" onClick={run.cancelConfirm}>
              {t('deepwiki.generate.confirmCancel', 'Cancel')}
            </BaseBtn>
            <BaseBtn variant="elitea" onClick={run.confirm} data-testid="wiki-generate-confirm">
              {t('deepwiki.generate.confirmStart', 'Generate')}
            </BaseBtn>
          </>
        ),
      }}
    />
  );
}
