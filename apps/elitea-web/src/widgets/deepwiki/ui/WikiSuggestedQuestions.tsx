/**
 * The page's suggested questions as buttons (issue 3994 L5): one click asks
 * it. Nothing when the page has none.
 */
import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { BaseBtn } from '@/shared/ui/BaseBtn';

export function WikiSuggestedQuestions({
  questions,
  onAsk,
}: {
  readonly questions: readonly string[];
  readonly onAsk: (question: string) => void;
}): React.JSX.Element | null {
  if (questions.length === 0) return null;
  return (
    <Box component="section" sx={{ display: 'grid', gap: 0.5, marginTop: 2 }} data-testid="wiki-suggested-questions">
      <Typography variant="labelSmall" component="p" sx={{ color: 'role.textMuted' }}>
        {t('deepwiki.questions.title', 'Suggested for this page')}
      </Typography>
      {questions.map((question) => (
        <BaseBtn
          key={question}
          variant="tertiary"
          size="small"
          sx={{ justifyContent: 'flex-start', textAlign: 'start' }}
          onClick={() => {
            onAsk(question);
          }}
          data-testid="wiki-suggested-question"
        >
          {question}
        </BaseBtn>
      ))}
    </Box>
  );
}
