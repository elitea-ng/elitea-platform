/**
 * The ask panel: a question, what the agent did, and the answer with its
 * citations.
 *
 * THE STEPS ARE SHOWN WHILE THE QUESTION RUNS AND DROPPED WHEN IT LANDS. They
 * are the evidence that something is happening during a wait that is measured
 * in tens of seconds; once the answer is there, they are noise beside it. The
 * legacy screen kept them behind a disclosure, which is the same decision made
 * for a rail 300 pixels wide.
 *
 * A CITATION IS A LINK. An answer a reader cannot check against the graph it
 * came from is an answer they have to trust; clicking an entity opens it in
 * the browser, which is what makes the answer falsifiable.
 *
 * THE QUESTION AND THE ANSWER ARE TWO BLOCKS. The question is the user's
 * bubble, as in the DeepWiki chat (widgets/deepwiki/ui/WikiChatMessages.tsx),
 * and plain text, because it is what they typed. The answer is MARKDOWN from a
 * model, rendered through `shared/ui/Markdown` with literal HTML dropped and a
 * copy button on every code block. Until #3969 both were `Typography`
 * variants with no element mapping, so both were inline spans and the
 * question ran into the first line of the answer.
 */
import { useState } from 'react';

import type { Theme } from '@mui/material/styles';

import Box from '@mui/material/Box';
import Paper from '@mui/material/Paper';
import Stack from '@mui/material/Stack';
import TextField from '@mui/material/TextField';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { BannerMessage } from '@/shared/ui/BannerMessage';
import { BaseBtn } from '@/shared/ui/BaseBtn';
import { Markdown } from '@/shared/ui/Markdown';

import type { AskTurn } from '../model/useInventoryAsk';
import { AskCitations } from './AskCitations';

const panelSx = { display: 'flex', flexDirection: 'column', gap: 1.5, height: '100%' } as const;
const transcriptSx = { flex: 1, minHeight: 0, overflowY: 'auto', display: 'flex', flexDirection: 'column', gap: 2 } as const;
const composerSx = { display: 'flex', alignItems: 'flex-start', gap: 1 } as const;
const headerSx = { display: 'flex', justifyContent: 'flex-end', alignItems: 'center', gap: 1 } as const;
const turnSx = { display: 'flex', flexDirection: 'column', gap: 1 } as const;
const questionSx = {
  alignSelf: 'flex-end',
  maxWidth: '92%',
  p: 1,
  backgroundColor: (theme: Theme) => theme.vars.palette.background.highlightUserMessage,
} as const;
const questionTextSx = { whiteSpace: 'pre-wrap', overflowWrap: 'anywhere' } as const;

/** The user's question: a block of its own, plain text, never Markdown. */
function QuestionBubble({ question }: { readonly question: string }): React.JSX.Element {
  return (
    <Paper variant="outlined" sx={questionSx} data-testid="inventory-ask-question">
      <Typography component="div" variant="bodyMedium" sx={questionTextSx}>
        {question}
      </Typography>
    </Paper>
  );
}

export interface InventoryAskPanelProps {
  readonly turns: readonly AskTurn[];
  readonly pendingQuestion: string | null;
  readonly steps: readonly string[];
  readonly error: string | null;
  readonly onAsk: (question: string) => void;
  readonly onStop: () => void;
  readonly onClear: () => void;
  /** The id of the entity a cited name refers to, or null when the graph holds none. */
  readonly resolveEntity: (name: string) => Promise<string | null>;
  /** Opens a cited entity, by the id its name resolved to. */
  readonly onOpenEntity: (entityId: string) => void;
  /**
   * The saved-sessions menu (issue 3973), rendered beside Clear. Leave it
   * undefined while there is nothing saved, so an empty panel keeps its
   * layout.
   */
  readonly sessions?: React.ReactNode;
}

export function InventoryAskPanel({
  turns,
  pendingQuestion,
  steps,
  error,
  onAsk,
  onStop,
  onClear,
  resolveEntity,
  onOpenEntity,
  sessions,
}: InventoryAskPanelProps): React.JSX.Element {
  const [draft, setDraft] = useState('');
  const running = pendingQuestion !== null;

  return (
    <Box sx={panelSx} data-testid="inventory-ask-panel">
      {turns.length === 0 && sessions === undefined ? null : (
        <Box sx={headerSx}>
          {sessions}
          {turns.length === 0 ? null : (
            <BaseBtn variant="text" size="small" data-testid="inventory-ask-clear" disabled={running} onClick={onClear}>
              {t('inventory.ask.clear', 'Clear')}
            </BaseBtn>
          )}
        </Box>
      )}

      <Box sx={transcriptSx} data-testid="inventory-ask-transcript">
        {turns.length === 0 && !running ? (
          <Typography variant="bodyMedium" color="text.secondary" data-testid="inventory-ask-empty">
            {t(
              'inventory.ask.empty',
              'Ask a question about this knowledge graph. The answer names the entities it came from.',
            )}
          </Typography>
        ) : null}

        {turns.map((turn, index) => (
          <Box key={`${index}:${turn.question}`} sx={turnSx} data-testid="inventory-ask-turn">
            <QuestionBubble question={turn.question} />
            {turn.failed === true ? (
              <BannerMessage variant="error" message={turn.answer} />
            ) : (
              <Markdown renderHtml={false} copyableCode data-testid="inventory-ask-answer">
                {turn.answer}
              </Markdown>
            )}
            <AskCitations citations={turn.citations} resolveEntity={resolveEntity} onOpenEntity={onOpenEntity} />
          </Box>
        ))}

        {pendingQuestion === null ? null : (
          <Box sx={turnSx} data-testid="inventory-ask-running">
            <QuestionBubble question={pendingQuestion} />
            <Stack spacing={0.5} data-testid="inventory-ask-steps">
              {steps.length === 0 ? (
                <Typography variant="bodySmall" color="text.secondary">
                  {t('inventory.ask.thinking', 'Reading the graph…')}
                </Typography>
              ) : (
                steps.map((step, index) => (
                  <Typography key={`${index}:${step}`} variant="bodySmall" color="text.secondary">
                    {step}
                  </Typography>
                ))
              )}
            </Stack>
          </Box>
        )}

        {error === null ? null : <BannerMessage variant="error" message={error} />}
      </Box>

      <Box
        component="form"
        sx={composerSx}
        onSubmit={(event) => {
          event.preventDefault();
          const question = draft.trim();
          if (question === '' || running) return;
          setDraft('');
          onAsk(question);
        }}
      >
        <TextField
          fullWidth
          multiline
          size="small"
          maxRows={4}
          value={draft}
          disabled={running}
          // ON THE INPUT, not on the TextField. An unrecognised prop passed to
          // TextField lands on the root FormControl <div>, so a test id put
          // there names an element that cannot be typed into and is never
          // disabled — a locator that resolves and does nothing, in a browser
          // journey as well as in a unit test.
          slotProps={{ htmlInput: { 'data-testid': 'inventory-ask-input' } }}
          placeholder={t('inventory.ask.placeholder', 'Ask about this inventory…')}
          onChange={(event) => {
            setDraft(event.target.value);
          }}
        />
        {running ? (
          <BaseBtn variant="alarm" size="small" data-testid="inventory-ask-stop" onClick={onStop}>
            {t('inventory.ask.stop', 'Stop')}
          </BaseBtn>
        ) : (
          <BaseBtn variant="elitea" size="small" type="submit" data-testid="inventory-ask-send">
            {t('inventory.ask.send', 'Ask')}
          </BaseBtn>
        )}
      </Box>
    </Box>
  );
}
