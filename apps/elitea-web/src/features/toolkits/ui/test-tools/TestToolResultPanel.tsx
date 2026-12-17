/**
 * What one synchronous tool run came back with.
 *
 * The legacy panel this ports (`qa/elitea-testing-public`'s Test-Settings case
 * reads it as `test_tool_result_content`) showed the tool's RAW result, and
 * that is what a person testing a credential needs: the branch names, the
 * project keys, the page titles the provider actually returned. So the ok
 * branch renders the payload verbatim rather than a "Success" chip.
 *
 * ONE BRANCH PER OUTCOME, and no default. `TestToolkitToolOutcome`
 * (`../../api/toolkitTestRun.ts`) is a closed union of the five things
 * `internal/api/v2/toolkitrun/response.go` can write plus the transport
 * catch-all; a `switch` that fell through to a generic message would turn "this
 * toolkit type cannot run tools on this deployment" into "something went
 * wrong", which is the difference between a fixable configuration and a
 * mystery.
 *
 * Issue 3955 (v1 parity): a settled run is headed by the tool's name and how
 * long it took, and one click clears it. A result that is one string wrapped
 * in an object (an MCP tool answers `{"output": "…"}`) is shown as that
 * string, so its line breaks read as line breaks and not as `\n`.
 *
 * The timeout branch keeps the JOB ID. A bounded wait that expired is not a
 * failed run — the run is still going, server-side — and the id is the only
 * handle anyone has on it afterwards.
 */
import type { ReactNode } from 'react';
import { useCallback, useState } from 'react';

import ContentCopyIcon from '@mui/icons-material/ContentCopy';
import DeleteSweepOutlinedIcon from '@mui/icons-material/DeleteSweepOutlined';
import Box from '@mui/material/Box';
import CircularProgress from '@mui/material/CircularProgress';
import IconButton from '@mui/material/IconButton';
import Tooltip from '@mui/material/Tooltip';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import { t } from '@/shared/i18n';
import { tryCopyToClipboard } from '@/shared/lib/clipboard';

import type { TestToolkitToolOutcome } from '../../api/toolkitTestRun';

/** The run an outcome answers: the tool that was called and how long the call took. */
export interface TestToolRunSummary {
  readonly toolName: string;
  /** The round trip of the request this page made, admission and queueing included; absent for a result read by polling. */
  readonly durationMs?: number | undefined;
}

export interface TestToolResultPanelProps {
  readonly outcome: TestToolkitToolOutcome | undefined;
  readonly isRunning: boolean;
  /** The settled run's tool and duration; absent for an outcome recovered after a reload. */
  readonly run?: TestToolRunSummary | undefined;
  /** Clears the result. Absent: no clear button. */
  readonly onClear?: (() => void) | undefined;
}

/**
 * The result payload as text. An object is pretty-printed; a string is shown as
 * it came.
 *
 * Not exported: its only caller is `OutcomeBody` below, and an export with no
 * importer fails the `knip --max-issues 0` gate. Its behaviour is measured
 * through the rendered payload instead.
 */
function formatToolResult(result: unknown): string {
  if (typeof result === 'string') return result;
  if (result === undefined) return '';
  const wrapped = singleStringField(result);
  if (wrapped !== undefined) return wrapped;
  try {
    const text = JSON.stringify(result, null, 2);
    // `JSON.stringify` answers `undefined` (not a string) for a function or a
    // bare `undefined` inside a container. Falling through to a cast would put
    // the word "undefined" on screen as if the tool had returned it.
    return text ?? '';
  } catch {
    // A cyclic payload is still a real answer, so it is described rather than
    // swallowed. `JSON.stringify` is what threw, so this is the one place a
    // non-JSON value has to be rendered some other way.
    return Object.prototype.toString.call(result);
  }
}

/** The keys a tool wraps its text answer in; any other single field is data and stays JSON. */
const TEXT_WRAPPER_KEYS: ReadonlySet<string> = new Set(['output', 'result', 'content', 'text']);

/** The string of an object whose only field is a text wrapper (`{"output": "…"}`), else `undefined`. */
function singleStringField(result: unknown): string | undefined {
  if (typeof result !== 'object' || result === null || Array.isArray(result)) return undefined;
  const entries = Object.entries(result);
  if (entries.length !== 1) return undefined;
  const [key, value] = entries[0] as [string, unknown];
  return TEXT_WRAPPER_KEYS.has(key) && typeof value === 'string' ? value : undefined;
}

/** "resolve-library-id (3.86 s round trip)": the tool and, when this page timed it, the request's round trip. */
function runSummaryText(run: TestToolRunSummary): string {
  if (run.durationMs === undefined) return run.toolName;
  const seconds = (run.durationMs / 1000).toFixed(2);
  return t('features.toolkits.testToolPane.runSummary', '{{tool}} ({{seconds}} s round trip)', { tool: run.toolName, seconds });
}

function RunSummary({ run, onClear }: { readonly run: TestToolRunSummary | undefined; readonly onClear: (() => void) | undefined }): ReactNode {
  if (run === undefined && onClear === undefined) return null;
  const clearLabel = t('features.toolkits.testToolPane.clearResult', 'Clear the result');
  return (
    <Box sx={okHeaderSx}>
      {run !== undefined && (
        <Typography
          variant="labelMedium"
          data-testid="test-tool-result-summary"
        >
          {runSummaryText(run)}
        </Typography>
      )}
      {onClear !== undefined && (
        <Tooltip
          title={clearLabel}
          placement="top"
        >
          <IconButton
            aria-label={clearLabel}
            size="small"
            onClick={onClear}
            sx={clearButtonSx}
            data-testid="test-tool-result-clear"
          >
            <DeleteSweepOutlinedIcon fontSize="small" />
          </IconButton>
        </Tooltip>
      )}
    </Box>
  );
}

/** The one `status` string each outcome carries, for the DOM and for a journey to read. */
function statusOf(outcome: TestToolkitToolOutcome): string {
  return outcome.kind;
}

function referenceLabel(lookup?: 'request'): string {
  return lookup === 'request' ? t('features.toolkits.testToolPane.resultRequestId', 'Request reference:') : t('features.toolkits.testToolPane.resultJobId', 'Job id:');
}

/**
 * Issue 3680 (v1 parity, OneTest ELITEA-4758): one click puts the result on
 * the clipboard, and the pane says so. The confirmation is inline rather than
 * a toast — this slice has no toast to reach — and it never claims a copy
 * that did not happen (`tryCopyToClipboard` reports the outcome).
 */
function CopyResultButton({ text }: { readonly text: string }): ReactNode {
  const [copyState, setCopyState] = useState<'idle' | 'copied' | 'failed'>('idle');
  const onCopy = useCallback(() => {
    void tryCopyToClipboard(text).then((ok) => setCopyState(ok ? 'copied' : 'failed'));
  }, [text]);
  const label = t('features.toolkits.testToolPane.copyResult', 'Copy result');
  return (
    <Box sx={copyRowSx}>
      {copyState !== 'idle' && (
        <Typography
          variant="bodySmall"
          component="output"
          data-testid="test-tool-result-copy-status"
        >
          {copyState === 'copied'
            ? t('features.toolkits.testToolPane.copied', 'Text copied to clipboard.')
            : t('features.toolkits.testToolPane.copyFailed', 'The result could not be copied.')}
        </Typography>
      )}
      <Tooltip
        title={label}
        placement="top"
      >
        <IconButton
          aria-label={label}
          size="small"
          onClick={onCopy}
          data-testid="test-tool-result-copy"
        >
          <ContentCopyIcon fontSize="small" />
        </IconButton>
      </Tooltip>
    </Box>
  );
}

function OkBody({ outcome }: { readonly outcome: Extract<TestToolkitToolOutcome, { kind: 'ok' }> }): ReactNode {
  const text = formatToolResult(outcome.result);
  return (
    <>
      <Box sx={okHeaderSx}>
        <Typography variant="bodyMedium">{t('features.toolkits.testToolPane.resultOk', 'The tool ran and returned:')}</Typography>
        {/* Keyed on the text: a new result starts without the previous copy's confirmation. */}
        <CopyResultButton
          key={text}
          text={text}
        />
      </Box>
      <Box
        component="pre"
        data-testid="test-tool-result-payload"
        sx={payloadSx}
      >
        {text}
      </Box>
      {outcome.truncated && (
        <Typography
          variant="bodySmall"
          data-testid="test-tool-result-truncated"
        >
          {t('features.toolkits.testToolPane.resultTruncated', 'The result was too large to show in full.')}
        </Typography>
      )}
    </>
  );
}

function OutcomeBody({ outcome }: { readonly outcome: Exclude<TestToolkitToolOutcome, { kind: 'indexStarted' | 'indexBusy' }> }): ReactNode {
  switch (outcome.kind) {
    case 'ok':
      return <OkBody outcome={outcome} />;
    case 'authorizationRequired':
      return <Typography variant="bodyMedium">{t('features.toolkits.testToolPane.authorizationRequired', 'Authorize this toolkit to run the selected tool.')}</Typography>;
    case 'skipped':
      return <Typography variant="bodyMedium">{t('features.toolkits.testToolPane.skipped', 'Tool run skipped.')}</Typography>;
    case 'toolError':
    case 'unsupportedToolkit':
    case 'unknownTool':
    case 'failure':
    case 'unconfirmed':
      return <Typography variant="bodyMedium">{outcome.message}</Typography>;
    case 'timeout':
      return (
        <>
          <Typography variant="bodyMedium">{outcome.message}</Typography>
          {outcome.taskId !== undefined && (
            <Typography
              variant="bodySmall"
              data-testid="test-tool-result-task-id"
            >
              {referenceLabel(outcome.lookup)} {outcome.taskId}
            </Typography>
          )}
        </>
      );
  }
}

function IndexStartedBody({ taskId, busy }: { readonly taskId: string; readonly busy: boolean }): ReactNode {
  return (
    <>
      <Typography variant="bodyMedium">{busy
        ? t('features.toolkits.testToolPane.indexBusy', 'An index run is already in progress; your parameters were not applied. Follow it in the Indexes tab.')
        : t('features.toolkits.testToolPane.indexStarted', 'Indexing started. Follow its progress and result in the Indexes tab.')}</Typography>
      <Typography variant="bodySmall" data-testid="test-tool-result-task-id">{referenceLabel()} {taskId}</Typography>
    </>
  );
}

export function TestToolResultPanel({ outcome, isRunning, run, onClear }: TestToolResultPanelProps): ReactNode {
  if (isRunning) {
    return (
      <Box
        sx={containerSx}
        data-testid="test-tool-result"
        data-status="running"
      >
        <CircularProgress size={16} />
        <Typography variant="bodyMedium">{t('features.toolkits.testToolPane.running', 'Running the tool…')}</Typography>
      </Box>
    );
  }
  if (outcome === undefined) return null;

  return (
    <Box
      sx={containerSx}
      data-testid="test-tool-result"
      data-status={statusOf(outcome)}
      // `output`, not `role="status"`: the same announcement, from the element
      // the platform already gives that meaning to.
      component="output"
    >
      <RunSummary
        run={run}
        onClear={onClear}
      />
      {outcome.kind === 'indexStarted' || outcome.kind === 'indexBusy' ? <IndexStartedBody taskId={outcome.taskId} busy={outcome.kind === 'indexBusy'} /> : <OutcomeBody outcome={outcome} />}
    </Box>
  );
}

const containerSx: SxProps<Theme> = (theme) => ({
  display: 'flex',
  flexDirection: 'column',
  gap: 1,
  marginTop: 2,
  padding: 1.5,
  borderRadius: theme.vars.shape.radiusSm,
  border: `.0625rem solid ${theme.vars.palette.divider}`,
  minWidth: 0,
});

const okHeaderSx: SxProps<Theme> = { display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 1 };
const copyRowSx: SxProps<Theme> = { display: 'flex', alignItems: 'center', gap: 0.5 };
const clearButtonSx: SxProps<Theme> = { marginLeft: 'auto' };

const payloadSx: SxProps<Theme> = (theme) => ({
  margin: 0,
  maxHeight: '18rem',
  overflow: 'auto',
  whiteSpace: 'pre-wrap',
  wordBreak: 'break-word',
  fontFamily: 'monospace',
  ...theme.typography.bodySmall,
  color: theme.vars.palette.text.secondary,
});
