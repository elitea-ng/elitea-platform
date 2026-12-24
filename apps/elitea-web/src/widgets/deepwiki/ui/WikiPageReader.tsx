/**
 * One wiki page, rendered — with every mermaid block drawn in a zoomable
 * viewport, and a quick fix offered for one that fails (DWIKI-007/008).
 *
 * WHY THIS IS A WIDGET. `shared/ui/Markdown` does not draw mermaid, and the
 * quick fix — the model round trip that rewrites a broken diagram — is
 * `features/chat-messages`' `useMermaidQuickFix`, which `no-sideways-features`
 * lets only a widget import. So the page is split HERE, from the document
 * model (issue 3986): text and code through `Markdown` with citation chips
 * and heading anchors, each ```mermaid block through `MermaidDiagram` inside
 * `DiagramViewport` (issue 3987), and the fix control beside the block that
 * failed, exactly as the canvas composes the same pieces.
 *
 * A page with no text says it is empty rather than rendering nothing. It is
 * not called a failure here: a user may have saved it empty, and a page the
 * engine failed to write is the frame's to report (the manifest marks it).
 *
 * THE FIX IS PROPOSED, NOT APPLIED. The legacy flow (DeepWikiApp.jsx:3205-3341)
 * showed the repaired block against the current one and saved only on Accept;
 * Undo restored the pre-fix content and saved that. Both are kept, and both
 * SAVE — a fix that only changed the screen would be gone on the next read.
 */
import { useCallback, useMemo, useState } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Stack from '@mui/material/Stack';
import Typography from '@mui/material/Typography';
import { useQueryClient } from '@tanstack/react-query';

import { parseWikiDocument, putWikiPage } from '@/entities/wiki';
import { MermaidQuickFixButton, useMermaidQuickFix } from '@/features/chat-messages';
import { extractMermaidBlocks, replaceMermaidBlock } from '@/features/wiki-editing';
import { t } from '@/shared/i18n';
import { BaseBtn } from '@/shared/ui/BaseBtn';
import { BaseModal } from '@/shared/ui/BaseModal';
import { lineDiff } from '@/shared/lib/lineDiff';
import { DiagramViewport } from '@/shared/ui/DiagramViewport';
import { DiffView } from '@/shared/ui/DiffView';
import { MermaidDiagram } from '@/shared/ui/MermaidDiagram';

import type { CitationSource } from '../lib/citationMarkup';
import { WikiReaderLayout, type WikiReaderLayoutProps } from './WikiReaderLayout';
import type { ProjectId } from '@elitea/client-core/ids';

interface WikiPageReaderProps {
  readonly projectId: ProjectId;
  /** `{wiki_id}/wiki_pages/...` — the object key the page is saved back under. */
  readonly pageKey: string;
  readonly markdown: string;
  /** The open version: its repository, provider and commit pin every code link. */
  readonly wiki: CitationSource;
  /** The shareable link of one of this page's headings. */
  readonly linkFor: (slug: string) => string;
  /** A table-of-contents entry was chosen; the URL follows it. */
  readonly onSelectSlug?: ((slug: string) => void) | undefined;
  /** The page, for the chat's page and section scopes (issue 3990). */
  readonly askPage?: WikiReaderLayoutProps['askPage'];
  readonly questions?: WikiReaderLayoutProps['questions'];
}

/** A proposed repair, held until the user decides. */
interface PendingFix {
  readonly blockIndex: number;
  readonly fixed: string;
}

/** The content before the last accepted fix, kept so it can be undone. */
interface AppliedFix {
  readonly previous: string;
}

/**
 * The quick-fix index of each diagram block, by its position among the
 * page's blocks. The fix rewrites the N-th ```mermaid block as the editing
 * feature counts them (line by line); the document model counts lexer
 * tokens. They agree on every page the engine writes, but a fence the lexer
 * reads differently (inside a list) must not send a fix to the wrong diagram:
 * each model block is matched to the next extracted block with the same code,
 * and one with no match gets no quick fix (-1).
 */
function fixIndexes(blocks: readonly { readonly kind: string; readonly code?: string }[], content: string): Map<number, number> {
  const extracted = extractMermaidBlocks(content);
  const out = new Map<number, number>();
  let cursor = 0;
  blocks.forEach((block, position) => {
    if (block.kind !== 'mermaid') return;
    const at = extracted.findIndex((candidate, index) => index >= cursor && candidate.code.trim() === (block.code ?? '').trim());
    out.set(position, at < 0 ? -1 : (extracted[at]?.index ?? -1));
    if (at >= 0) cursor = at + 1;
  });
  return out;
}

export function WikiPageReader({
  projectId,
  pageKey,
  markdown,
  wiki,
  linkFor,
  onSelectSlug,
  askPage,
  questions,
}: WikiPageReaderProps): React.JSX.Element {
  const queryClient = useQueryClient();
  // The content on screen. It starts as what was fetched and moves as fixes
  // are accepted or undone; every move is also SAVED, so the two never differ
  // for longer than one request.
  const [content, setContent] = useState(markdown);
  // The prop is the page as last READ; `content` is what this reader has
  // saved since. When the read changes underneath — the editor saved and the
  // page query refetched — the reader must follow it, or the screen keeps the
  // text from before the save (DWIKI-009 on the E2E stack: the bucket had the
  // edit, the reader did not). Adjusting state during render is React's own
  // recipe for "reset on prop change", and costs no effect.
  const [errors, setErrors] = useState<Record<number, string>>({});
  const [pending, setPending] = useState<PendingFix | null>(null);
  const [applied, setApplied] = useState<AppliedFix | null>(null);
  const [feedback, setFeedback] = useState<{ kind: 'success' | 'error'; text: string } | null>(null);
  const [saving, setSaving] = useState(false);
  const [seenMarkdown, setSeenMarkdown] = useState(markdown);
  if (seenMarkdown !== markdown) {
    setSeenMarkdown(markdown);
    // A re-read that carries what this reader itself saved is the echo of
    // that save (accept → save → invalidate → refetch), not a change from
    // outside: the undo it offers must survive it. Only a different text
    // replaces the content and drops the pending fix and the undo.
    if (markdown !== content) {
      setContent(markdown);
      setPending(null);
      setApplied(null);
    }
  }

  const quickFix = useMermaidQuickFix({ projectId });
  // Parsed ONCE per content: the blocks, the table of contents and the
  // page's sources all read this one model.
  const doc = useMemo(() => parseWikiDocument(content), [content]);
  const fixIndex = useMemo(() => fixIndexes(doc.blocks, content), [doc.blocks, content]);

  const save = useCallback(
    async (next: string): Promise<boolean> => {
      setSaving(true);
      try {
        await putWikiPage(projectId, pageKey, next);
        setContent(next);
        // The page query holds the fetched text; without this a reload of
        // the same wiki would show the pre-fix content until the cache aged.
        void queryClient.invalidateQueries({ queryKey: ['deepwiki', 'page'] });
        return true;
      } catch (error) {
        setFeedback({
          kind: 'error',
          text: t('deepwiki.fix.saveFailed', 'The page could not be saved: {{reason}}', {
            reason: error instanceof Error ? error.message : 'unknown error',
          }),
        });
        return false;
      } finally {
        setSaving(false);
      }
    },
    [pageKey, projectId, queryClient],
  );

  const accept = useCallback(async () => {
    if (pending === null) return;
    const previous = content;
    const next = replaceMermaidBlock(content, pending.blockIndex, pending.fixed);
    if (await save(next)) {
      setApplied({ previous });
      setPending(null);
      setFeedback({ kind: 'success', text: t('deepwiki.fix.applied', 'Diagram fixed and saved.') });
    }
  }, [content, pending, save]);

  const undo = useCallback(async () => {
    if (applied === null) return;
    if (await save(applied.previous)) {
      setApplied(null);
      setFeedback({ kind: 'success', text: t('deepwiki.fix.undone', 'The fix was undone and the page saved.') });
    }
  }, [applied, save]);

  const pendingDiff = useMemo(() => {
    if (pending === null) return null;
    const current = extractMermaidBlocks(content)[pending.blockIndex]?.code ?? '';
    return lineDiff(current, pending.fixed);
  }, [content, pending]);

  return (
    <Box data-testid="wiki-page-reader">
      {feedback === null ? null : (
        <Alert
          severity={feedback.kind}
          onClose={() => {
            setFeedback(null);
          }}
          sx={{ mb: 1 }}
          data-testid="wiki-page-feedback"
        >
          {feedback.text}
        </Alert>
      )}

      {applied === null ? null : (
        <Stack sx={{ flexDirection: 'row', alignItems: 'center', gap: 1, mb: 1 }}>
          <Typography variant="bodySmall" color="text.secondary">
            {t('deepwiki.fix.appliedNote', 'A diagram fix has been applied to this page.')}
          </Typography>
          <BaseBtn variant="tertiary" size="small" onClick={() => void undo()} disabled={saving} data-testid="wiki-fix-undo">
            {t('deepwiki.fix.undo', 'Undo fix')}
          </BaseBtn>
        </Stack>
      )}

      {content.trim() === '' ? (
        <Alert severity="info" data-testid="wiki-page-empty">
          {t('deepwiki.page.empty', 'This page is empty.')}
        </Alert>
      ) : (
        <WikiReaderLayout
          doc={doc}
          wiki={wiki}
          linkFor={linkFor}
          onSelectSlug={onSelectSlug}
          askPage={askPage}
          questions={questions}
          renderDiagram={(code, position) => {
            const index = fixIndex.get(position) ?? -1;
            const error = index < 0 ? '' : (errors[index] ?? '');
            return (
              <Box data-testid="wiki-mermaid-block" sx={{ my: 1 }}>
                <DiagramViewport label={t('deepwiki.diagram.label', 'Diagram')} data-testid="wiki-diagram">
                  <MermaidDiagram
                    code={code}
                    onError={(summary) => {
                      if (index < 0) return;
                      setErrors((previous) => (previous[index] === summary ? previous : { ...previous, [index]: summary }));
                    }}
                  />
                </DiagramViewport>
                {error === '' ? null : (
                  <MermaidQuickFixButton
                    quickFix={quickFix}
                    error={error}
                    code={code}
                    onFixed={(fixed) => {
                      setPending({ blockIndex: index, fixed });
                    }}
                    onError={(cause) => {
                      setFeedback({ kind: 'error', text: cause instanceof Error ? cause.message : String(cause) });
                    }}
                  />
                )}
              </Box>
            );
          }}
        />
      )}

      <BaseModal
        open={pending !== null}
        onClose={() => { setPending(null); }}
        variant="complex"
        title={t('deepwiki.fix.reviewTitle', 'Review the proposed fix')}
        content={pendingDiff === null ? null : <DiffView parts={pendingDiff} data-testid="wiki-fix-diff" />}
        actions={{
          node: (
            <>
              <BaseBtn variant="secondary" onClick={() => { setPending(null); }} data-testid="wiki-fix-reject">
                {t('deepwiki.fix.reject', 'Discard')}
              </BaseBtn>
              <BaseBtn variant="elitea" onClick={() => void accept()} loading={saving} data-testid="wiki-fix-accept">
                {t('deepwiki.fix.accept', 'Accept and save')}
              </BaseBtn>
            </>
          ),
        }}
      />
    </Box>
  );
}
