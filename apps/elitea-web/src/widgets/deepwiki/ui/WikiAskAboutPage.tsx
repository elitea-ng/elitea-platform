/**
 * "Ask about this page" (issue 3990), under the page's table of contents:
 * up to three questions made from the page's H2 headings ("Explain <H2>"),
 * and a plain "Ask about this page". Each opens the docked chat scoped to the
 * page, the question in the composer for the reader to send or edit.
 */
import ForumOutlinedIcon from '@mui/icons-material/ForumOutlined';
import Box from '@mui/material/Box';
import type { SxProps, Theme } from '@mui/material/styles';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { BaseBtn } from '@/shared/ui/BaseBtn';

import { explainQuestion } from '../model/chatScope';
import type { TocEntry } from './WikiToc';

/** How many suggestions the box offers. */
const SUGGESTIONS = 3;

const boxSx: SxProps<Theme> = {
  display: 'grid',
  gap: 0.5,
  marginTop: 3,
  paddingTop: 2,
  borderTopWidth: '0.0625rem',
  borderTopStyle: 'solid',
  borderTopColor: 'role.border',
};
const titleSx: SxProps<Theme> = { color: 'role.textMuted', marginBottom: 0.5 };
const suggestionSx: SxProps<Theme> = { justifyContent: 'flex-start', textAlign: 'start' };

/**
 * The questions the box suggests: the ones the engine wrote for the page
 * (issue 3994 L5, from what the planner asked it to cover) when it has any,
 * else the page's first H2 headings, as "Explain …".
 */
export function suggestedQuestions(
  entries: readonly TocEntry[],
  engine: readonly string[] = [],
): { readonly slug: string; readonly question: string }[] {
  if (engine.length > 0) return engine.slice(0, SUGGESTIONS).map((question) => ({ slug: question, question }));
  return entries
    .filter((entry) => entry.depth === 2)
    .slice(0, SUGGESTIONS)
    .map((entry) => ({ slug: entry.slug, question: explainQuestion(entry.label) }));
}

export function WikiAskAboutPage({
  entries,
  questions,
  onAsk,
}: {
  readonly entries: readonly TocEntry[];
  /** The engine's questions for the page (issue 3994 L5); the headings when none. */
  readonly questions?: readonly string[] | undefined;
  /** Open the chat about this page; with a question to start from, or none. */
  readonly onAsk: (question?: string) => void;
}): React.JSX.Element {
  const title = t('deepwiki.askPage.title', 'Ask about this page');
  return (
    <Box component="section" aria-label={title} sx={boxSx} data-testid="wiki-ask-page">
      <Typography variant="labelSmall" component="p" sx={titleSx}>
        {title}
      </Typography>
      {/* Keyed by slug: two H2s may share a label, never a slug. */}
      {suggestedQuestions(entries, questions).map(({ slug, question }) => (
        <BaseBtn
          key={slug}
          variant="tertiary"
          size="small"
          sx={suggestionSx}
          onClick={() => {
            onAsk(question);
          }}
          data-testid="wiki-ask-suggestion"
        >
          {question}
        </BaseBtn>
      ))}
      <BaseBtn
        variant="tertiary"
        size="small"
        sx={suggestionSx}
        startIcon={<ForumOutlinedIcon fontSize="small" />}
        onClick={() => {
          onAsk();
        }}
        data-testid="wiki-ask-page-open"
      >
        {t('deepwiki.askPage.open', 'Ask a question')}
      </BaseBtn>
    </Box>
  );
}
