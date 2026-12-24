/**
 * The code peek (issue 3994 L1): a cited range of a source file, opened from
 * a citation chip in a side panel, read at the wiki's commit.
 *
 *   ┌ src/storage.py · L3–5 · at 0123456 ─────────────── [×] ┐
 *   │ [Show 20 lines around] [Open on code host ↗] [Copy]   │
 *   │   3 │ def upload(…):            ← the cited range,     │
 *   │   4 │     …                        highlighted         │
 *   └────────────────────────────────────────────────────────┘
 *
 * The file is read on demand by the provider (`read_source`), with the source
 * toolkit's credential, and nothing is stored. The engine returns ±20 lines of
 * context with the range; the expander shows them.
 */
import { useState } from 'react';

import CloseIcon from '@mui/icons-material/Close';
import ContentCopyOutlinedIcon from '@mui/icons-material/ContentCopyOutlined';
import OpenInNewIcon from '@mui/icons-material/OpenInNew';
import UnfoldMoreIcon from '@mui/icons-material/UnfoldMore';
import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import IconButton from '@mui/material/IconButton';
import Link from '@mui/material/Link';
import type { SxProps, Theme } from '@mui/material/styles';
import Typography from '@mui/material/Typography';
import { useQuery } from '@tanstack/react-query';

import type { ToolkitSettings, WikiManifest } from '@/entities/wiki';
import { t } from '@/shared/i18n';
import { tryCopyToClipboard } from '@/shared/lib/clipboard';
import { AnimatedLoadingText } from '@/shared/ui/AnimatedLoadingText';
import { BaseBtn } from '@/shared/ui/BaseBtn';
import { ResizableDrawer } from '@/shared/ui/ResizableDrawer';

import { readSource, type SourceFile } from '../api/readSourceApi';
import { citationHref, rangeLabel, type CitationSource, type WikiCitation } from '../lib/citationMarkup';
import type { ProjectId } from '@elitea/client-core/ids';

type FileCitation = Extract<WikiCitation, { kind: 'file' }>;

export interface CodePeekPanelProps {
  readonly projectId: ProjectId;
  readonly settings: ToolkitSettings;
  /** The open wiki version: its commit pins the read, its id keys it. */
  readonly wiki: CitationSource & Pick<WikiManifest, 'wiki_id'>;
  /** The citation on show; null closes the panel. */
  readonly citation: FileCitation | null;
  readonly onClose: () => void;
}

const headerSx: SxProps<Theme> = {
  display: 'flex',
  alignItems: 'center',
  gap: 1,
  padding: 1.5,
  borderBottomWidth: '0.0625rem',
  borderBottomStyle: 'solid',
  borderBottomColor: 'role.border',
};
const linkSx: SxProps<Theme> = { display: 'inline-flex', alignItems: 'center', gap: 0.5, paddingX: 1 };
const actionsSx: SxProps<Theme> = { display: 'flex', flexWrap: 'wrap', gap: 1, paddingX: 1.5, paddingY: 1 };
const codeSx: SxProps<Theme> = (theme: Theme) => ({
  flex: 1,
  minHeight: 0,
  overflow: 'auto',
  margin: 0,
  paddingY: 1,
  fontFamily: theme.typography.fontFamilyMono,
  fontSize: theme.typography.bodySmall.fontSize,
  backgroundColor: theme.vars.palette.role.codeBg,
  color: theme.vars.palette.role.codeText,
});
const lineSx = { display: 'flex', whiteSpace: 'pre', paddingRight: 2 } as const;
const citedSx = { ...lineSx, backgroundColor: 'role.selected' } as const;
const numberSx: SxProps<Theme> = {
  flexShrink: 0,
  width: '4rem',
  paddingRight: 1.5,
  textAlign: 'end',
  color: 'role.textMuted',
  userSelect: 'none',
};

/** The lines on show: the cited range, or the range with its context. */
function visibleLines(file: SourceFile, expanded: boolean): { readonly number: number; readonly text: string }[] {
  const lines = file.lines.map((text, index) => ({ number: file.first_line + index, text }));
  return expanded ? lines : lines.filter((line) => line.number >= file.start_line && line.number <= file.end_line);
}

/** The cited lines' text, as copy puts it on the clipboard. */
export function citedText(file: SourceFile): string {
  return visibleLines(file, false)
    .map((line) => line.text)
    .join('\n');
}

function PeekLines({ file, expanded }: { readonly file: SourceFile; readonly expanded: boolean }): React.JSX.Element {
  return (
    <Box component="pre" sx={codeSx} data-testid="wiki-peek-code">
      {visibleLines(file, expanded).map((line) => {
        const cited = line.number >= file.start_line && line.number <= file.end_line;
        return (
          <Box
            key={line.number}
            component="span"
            sx={cited ? citedSx : lineSx}
            data-cited={cited ? '' : undefined}
            data-testid="wiki-peek-line"
          >
            <Box component="span" sx={numberSx}>
              {line.number}
            </Box>
            {line.text}
          </Box>
        );
      })}
    </Box>
  );
}

function PeekActions({
  file,
  href,
  expanded,
  onToggle,
}: {
  readonly file: SourceFile;
  readonly href: string | null;
  readonly expanded: boolean;
  readonly onToggle: () => void;
}): React.JSX.Element {
  const [copied, setCopied] = useState(false);
  const hasContext = file.first_line < file.start_line || file.last_line > file.end_line;
  return (
    <Box sx={actionsSx}>
      {hasContext ? (
        <BaseBtn
          variant="tertiary"
          size="small"
          startIcon={<UnfoldMoreIcon fontSize="small" />}
          onClick={onToggle}
          aria-expanded={expanded}
          data-testid="wiki-peek-expand"
        >
          {expanded
            ? t('deepwiki.peek.collapse', 'Cited lines only')
            : t('deepwiki.peek.expand', 'Show 20 lines around')}
        </BaseBtn>
      ) : null}
      {href === null ? null : (
        <Link
          href={href}
          target="_blank"
          rel="noopener noreferrer"
          variant="labelMedium"
          sx={linkSx}
          data-testid="wiki-peek-open"
        >
          <OpenInNewIcon fontSize="small" aria-hidden />
          {t('deepwiki.peek.open', 'Open on code host')}
        </Link>
      )}
      <BaseBtn
        variant="tertiary"
        size="small"
        startIcon={<ContentCopyOutlinedIcon fontSize="small" />}
        onClick={() => {
          void tryCopyToClipboard(citedText(file)).then(setCopied);
        }}
        data-testid="wiki-peek-copy"
      >
        {copied ? t('deepwiki.peek.copied', 'Copied') : t('deepwiki.peek.copy', 'Copy')}
      </BaseBtn>
    </Box>
  );
}

function PeekBody({
  projectId,
  settings,
  wiki,
  citation,
}: Omit<CodePeekPanelProps, 'citation' | 'onClose'> & { readonly citation: FileCitation }): React.JSX.Element {
  const [expanded, setExpanded] = useState(false);
  const query = useQuery({
    // Keyed by the wiki too: without a commit, two wikis' same path is two files.
    queryKey: [
      'deepwiki',
      'peek',
      projectId,
      wiki.wiki_id,
      citation.path,
      citation.startLine,
      citation.endLine,
      wiki.commit_hash,
    ],
    queryFn: ({ signal }) =>
      readSource(
        {
          projectId,
          settings,
          path: citation.path,
          startLine: citation.startLine,
          endLine: citation.endLine,
          commitHash: wiki.commit_hash,
        },
        signal,
      ),
    retry: false,
    // A commit's lines never change; a branch head's may.
    staleTime: wiki.commit_hash ? Infinity : 0,
  });
  if (query.isPending)
    return (
      <Box sx={{ padding: 2 }}>
        <AnimatedLoadingText text={t('deepwiki.peek.loading', 'Reading the file…')} />
      </Box>
    );
  if (query.isError) {
    return (
      <Alert severity="error" sx={{ margin: 1.5 }} data-testid="wiki-peek-error">
        {query.error.message}
      </Alert>
    );
  }
  return (
    <>
      <PeekActions
        file={query.data}
        href={citationHref(citation, wiki)}
        expanded={expanded}
        onToggle={() => {
          setExpanded((value) => !value);
        }}
      />
      <PeekLines file={query.data} expanded={expanded} />
    </>
  );
}

export function CodePeekPanel({ projectId, settings, wiki, citation, onClose }: CodePeekPanelProps): React.JSX.Element {
  const range = citation === null ? '' : rangeLabel(citation.startLine, citation.endLine);
  const commit = (wiki.commit_hash ?? '').slice(0, 7);
  return (
    <ResizableDrawer
      open={citation !== null}
      onClose={onClose}
      initialWidth={560}
      minWidth={360}
      maxWidth={960}
      aria-label={t('deepwiki.peek.title', 'Source file')}
      data-testid="wiki-peek"
    >
      <Box sx={headerSx}>
        <Box sx={{ flex: 1, minWidth: 0 }}>
          <Typography variant="labelMedium" noWrap data-testid="wiki-peek-path">
            {citation?.path ?? ''}
          </Typography>
          <Typography variant="bodySmall" sx={{ color: 'role.textMuted' }} noWrap>
            {[range, commit === '' ? '' : t('deepwiki.peek.atCommit', 'at {{commit}}', { commit })]
              .filter(Boolean)
              .join(' · ')}
          </Typography>
        </Box>
        <IconButton
          color="tertiary"
          aria-label={t('deepwiki.peek.close', 'Close')}
          onClick={onClose}
          data-testid="wiki-peek-close"
        >
          <CloseIcon fontSize="small" />
        </IconButton>
      </Box>
      {citation === null ? null : (
        <PeekBody
          key={`${citation.path}:${String(citation.startLine)}`}
          projectId={projectId}
          settings={settings}
          wiki={wiki}
          citation={citation}
        />
      )}
    </ResizableDrawer>
  );
}
