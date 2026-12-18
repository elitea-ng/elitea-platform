/**
 * A generation's progress, inline (issue 3989): a card at the foot of the
 * page tree while a wiki exists, or in the empty state's hero when the run
 * is the first.
 *
 *   ┌ Generating · Writing pages · 2:41          [Stop] ┐
 *   │ 12 of 24 pages                                    │
 *   │ ⟳ Request flow   ⟳ Storage   …                    │
 *   │ ▸ Show steps                                      │
 *   └───────────────────────────────────────────────────┘
 *
 * "x of y pages" and the written pages need the engine's page counts (E1,
 * issue 3985); without them the card shows the step only. A settled run
 * keeps its card — a run that completes must not hide its own outcome —
 * until it is closed; a failed one offers Retry.
 */
import { useEffect, useState } from 'react';

import AutorenewIcon from '@mui/icons-material/Autorenew';
import CloseIcon from '@mui/icons-material/Close';
import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Collapse from '@mui/material/Collapse';
import IconButton from '@mui/material/IconButton';
import type { SxProps, Theme } from '@mui/material/styles';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { BaseBtn } from '@/shared/ui/BaseBtn';

import type { GenerationRun } from '../model/useGenerationRun';

const cardSx: SxProps<Theme> = (theme: Theme) => ({
  display: 'flex',
  flexDirection: 'column',
  gap: 1,
  padding: 1.5,
  borderWidth: '0.0625rem',
  borderStyle: 'solid',
  borderColor: theme.vars.palette.role.border,
  borderRadius: theme.vars.shape.radiusMd,
  backgroundColor: theme.vars.palette.role.surface,
});
const rowSx: SxProps<Theme> = { display: 'flex', alignItems: 'center', gap: 1 };
const writtenSx: SxProps<Theme> = { display: 'flex', flexWrap: 'wrap', columnGap: 1.5, rowGap: 0.5 };
const writtenPageSx: SxProps<Theme> = { display: 'flex', alignItems: 'center', gap: 0.5, color: 'role.textMuted' };

/** `2:41`, `1:02:41`: minutes and seconds since `startedAt`. */
export function elapsedLabel(ms: number): string {
  const seconds = Math.max(Math.floor(ms / 1000), 0);
  const pad = (value: number) => String(value).padStart(2, '0');
  const h = Math.floor(seconds / 3600);
  const m = Math.floor((seconds % 3600) / 60);
  const s = seconds % 60;
  return h > 0 ? `${String(h)}:${pad(m)}:${pad(s)}` : `${String(m)}:${pad(s)}`;
}

/** The time since `startedAt`, ticking each second while `running`. */
function useElapsed(startedAt: number | null, running: boolean): string | null {
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    if (!running) return undefined;
    const timer = setInterval(() => {
      setNow(Date.now());
    }, 1000);
    return () => {
      clearInterval(timer);
    };
  }, [running]);
  return startedAt === null ? null : elapsedLabel(now - startedAt);
}

/** One page written again (issue 3994 L7) says so in the same card. */
function pageHeadline(run: GenerationRun): string {
  if (run.status === 'completed') return t('deepwiki.regenerate.done', 'Page regenerated');
  if (run.status === 'error') return t('deepwiki.regenerate.failed', 'Page regeneration failed');
  if (run.status === 'stopped') return t('deepwiki.regenerate.stopped', 'Page regeneration stopped');
  return t('deepwiki.regenerate.running', 'Regenerating page');
}

function headline(run: GenerationRun, elapsed: string | null): string {
  if (run.kind === 'page' && run.status !== 'running') return pageHeadline(run);
  if (run.status === 'completed') return t('deepwiki.generation.done', 'Wiki generated');
  if (run.status === 'error') return t('deepwiki.generation.failed', 'Generation failed');
  if (run.status === 'stopped') return t('deepwiki.generation.stopped', 'Generation stopped');
  const parts = [run.kind === 'page' ? pageHeadline(run) : t('deepwiki.generation.running', 'Generating')];
  // Once the engine counts pages, its latest step IS the count, shown on its
  // own line below: the headline keeps to the state and the time.
  const step = run.counts === null ? run.message.trim() : '';
  if (step !== '') parts.push(step);
  if (elapsed !== null) parts.push(elapsed);
  return parts.join(' · ');
}

function Counts({ run }: { readonly run: GenerationRun }): React.JSX.Element | null {
  if (run.counts === null) return null;
  return (
    <Typography variant="bodySmall" data-testid="wiki-generation-counts">
      {run.counts.failed > 0
        ? t('deepwiki.generation.pagesFailed', '{{done}} of {{total}} pages ({{failed}} failed)', { ...run.counts })
        : t('deepwiki.generation.pages', '{{done}} of {{total}} pages', { ...run.counts })}
    </Typography>
  );
}

/** The pages this run has written, ⟳ until the run lands them. */
function Written({ run }: { readonly run: GenerationRun }): React.JSX.Element | null {
  if (run.written.length === 0 || !run.running) return null;
  return (
    <Box sx={writtenSx} data-testid="wiki-generation-written" aria-label={t('deepwiki.generation.written', 'Pages written so far')}>
      {run.written.map((title) => (
        <Typography key={title} variant="bodySmall" sx={writtenPageSx}>
          <AutorenewIcon fontSize="inherit" aria-hidden />
          {title}
        </Typography>
      ))}
    </Box>
  );
}

function Steps({ run }: { readonly run: GenerationRun }): React.JSX.Element | null {
  const [open, setOpen] = useState(false);
  if (run.steps.length === 0) return null;
  return (
    <Box>
      <BaseBtn
        variant="tertiary"
        size="small"
        aria-expanded={open}
        onClick={() => {
          setOpen((value) => !value);
        }}
        data-testid="wiki-generation-steps-toggle"
      >
        {open ? t('deepwiki.generation.hideSteps', 'Hide steps') : t('deepwiki.generation.showSteps', 'Show steps')}
      </BaseBtn>
      {/* Mounted while closed: the log is the run's record, read by tests and kept across toggles. */}
      <Collapse in={open}>
        <Box sx={{ display: 'flex', flexDirection: 'column', gap: 0.5, paddingTop: 0.5 }} data-testid="wiki-generation-log">
          {run.steps.map((step) => (
            <Typography key={step.id} variant="bodySmall" sx={{ color: 'role.textMuted' }}>
              {step.message}
            </Typography>
          ))}
        </Box>
      </Collapse>
    </Box>
  );
}

function Actions({ run }: { readonly run: GenerationRun }): React.JSX.Element {
  if (run.running) {
    return (
      <BaseBtn variant="alarm" size="small" loading={run.stopping} onClick={() => void run.stop()} data-testid="wiki-generation-stop">
        {t('deepwiki.generation.stop', 'Stop')}
      </BaseBtn>
    );
  }
  return (
    <>
      {/* A page's Retry would start a whole generation: the page action retries a page. */}
      {run.status === 'error' && run.kind === 'wiki' ? (
        <BaseBtn variant="secondary" size="small" onClick={run.request} disabled={!run.canStart} data-testid="wiki-generation-retry">
          {t('deepwiki.generation.retry', 'Retry')}
        </BaseBtn>
      ) : null}
      <IconButton color="tertiary" aria-label={t('deepwiki.generation.close', 'Close')} onClick={run.dismiss} data-testid="wiki-generation-close">
        <CloseIcon fontSize="small" />
      </IconButton>
    </>
  );
}

export function WikiGenerationCard({ run }: { readonly run: GenerationRun }): React.JSX.Element | null {
  const elapsed = useElapsed(run.startedAt, run.running);
  if (!run.shown) return null;
  return (
    <Box sx={cardSx} aria-live="polite" data-testid="wiki-generation-status" data-status={run.status}>
      {run.status === 'idle' ? null : (
        <Box sx={rowSx}>
          <Typography variant="labelMedium" sx={{ flex: 1, minWidth: 0 }} data-testid="wiki-generation-headline">
            {headline(run, elapsed)}
          </Typography>
          <Actions run={run} />
        </Box>
      )}
      {run.status === 'error' && run.message !== '' ? (
        <Typography variant="bodySmall" sx={{ color: 'role.danger' }} data-testid="wiki-generation-error">
          {run.message}
        </Typography>
      ) : null}
      <Counts run={run} />
      <Written run={run} />
      {run.startError === null ? null : (
        <Alert severity="error" data-testid="wiki-generate-error" onClose={() => { run.setStartError(null); }}>
          {run.startError}
        </Alert>
      )}
      <Steps run={run} />
    </Box>
  );
}
