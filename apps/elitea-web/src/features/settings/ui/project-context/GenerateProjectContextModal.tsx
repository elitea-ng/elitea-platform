/**
 * GenerateProjectContextModal — modal for generating a project context draft
 * with AI, reviewing it, and applying it.
 * Ported from `apps/elitea-ui/src/[fsd]/features/settings/ui/project-context/GenerateProjectContextModal.jsx`,
 * merged with the step-machine pattern from
 * `features/agents/ui/generate-agent-modal/GenerateAgentModal.tsx`.
 *
 * Uses the handwritten `useGenerateProjectContextDraftMutation` hook.
 */
import type { ReactNode } from 'react';
import { useCallback, useState } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import CircularProgress from '@mui/material/CircularProgress';
import TextField from '@mui/material/TextField';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { BaseBtn } from '@/shared/ui/BaseBtn';
import { BaseModal } from '@/shared/ui/BaseModal';
import { EliteaApiError } from '@/shared/api/generated/mutator';

import { useGenerateProjectContextDraftMutation } from '@/entities/project';

import {
  APPLY_MODE,
  type ApplyMode,
  GenerateProjectContextReviewForm,
} from './GenerateProjectContextReviewForm';

/** The server's `projectBackgroundMaxLength` and the editor's own cap. */
const PROJECT_BACKGROUND_MAX_LENGTH = 2500;

type Step = 'input' | 'loading' | 'review';

/**
 * Surfaces the backend's own error detail instead of a fixed generic
 * string — old-app parity: `entities/generate-entity-with-ai/ui/
 * GenerateEntityModal.jsx:142-151`'s
 * `generateError?.data?.error || generateError?.data?.detail || fallback`.
 * This transport's equivalent of the old RTK-Query `.data` envelope is
 * `EliteaApiError.failure.body` (`shared/api/generated/mutator.ts`'s
 * `HttpFailure` — the parsed JSON response body of an HTTP failure); the
 * documented backend convention is a flat `{"error": "message"}`, but
 * `detail` is checked too to mirror the old app's exact fallback chain.
 */
function generateErrorMessage(error: unknown): string {
  if (error instanceof EliteaApiError && error.failure.kind === 'http') {
    const body = error.failure.body;
    if (body && typeof body === 'object') {
      const { error: errorField, detail } = body as { error?: unknown; detail?: unknown };
      if (typeof errorField === 'string' && errorField.trim()) return errorField;
      if (typeof detail === 'string' && detail.trim()) return detail;
    }
  }
  return t('entities.projectContext.generateModal.generateFailed', 'Failed to generate. Please try again.');
}

export interface GenerateProjectContextModalProps {
  readonly open: boolean;
  readonly onClose: () => void;
  /** Currently-selected project id — threaded down from the route. */
  readonly projectId: string;
  /** Existing context content — used to decide whether to show replace/append options. */
  readonly existingContent: string;
  /** Called with the (potentially transformed) generated content on approve. */
  readonly onApply: (content: string) => void;
}

export function GenerateProjectContextModal({
  open,
  onClose,
  projectId,
  existingContent,
  onApply,
}: GenerateProjectContextModalProps): ReactNode {
  const { mutateAsync: generateDraft, error: generateError } =
    useGenerateProjectContextDraftMutation(projectId);

  const [step, setStep] = useState<Step>('input');
  const [description, setDescription] = useState('');
  const [draft, setDraft] = useState<{ project_background?: string }>({ project_background: '' });
  const [isDraftValid, setIsDraftValid] = useState(true);
  const [applyMode, setApplyMode] = useState<ApplyMode>(APPLY_MODE.REPLACE);

  const hasExistingContent = Boolean(existingContent?.trim());
  const existingContentLength = existingContent?.trimEnd().length ?? 0;

  /* ── step transitions ──────────────────────────────────────────────── */

  const handleClose = useCallback(() => {
    setStep('input');
    setDescription('');
    setDraft({ project_background: '' });
    setApplyMode(APPLY_MODE.REPLACE);
    onClose();
  }, [onClose]);

  const handleBack = useCallback(() => {
    setStep('input');
    setDraft({ project_background: '' });
  }, []);

  /* ── action handlers ───────────────────────────────────────────────── */

  const handleGenerate = useCallback(async () => {
    if (!description.trim()) return;

    setStep('loading');

    try {
      // An existing context is sent so the draft REFINES it (server EDIT mode) rather than ignoring it. The
      // server truncates to the same bound the editor enforces, so cut here too and the request says what is used.
      const response = await generateDraft({
        user_description: description,
        ...(hasExistingContent
          ? { current_project_background: existingContent.trim().slice(0, PROJECT_BACKGROUND_MAX_LENGTH) }
          : {}),
      });
      setDraft({ project_background: response.project_background || '' });
      setStep('review');
    } catch {
      setStep('input');
    }
  }, [description, generateDraft, hasExistingContent, existingContent]);

  const handleApprove = useCallback(() => {
    const generated = draft.project_background || '';

    if (hasExistingContent && applyMode === APPLY_MODE.APPEND) {
      onApply(existingContent.trimEnd() + '\n\n' + generated);
    } else {
      onApply(generated);
    }

    handleClose();
  }, [draft, hasExistingContent, applyMode, existingContent, onApply, handleClose]);

  /* ── render ────────────────────────────────────────────────────────── */

  const content =
    step === 'loading' ? (
      <Box
        sx={{
          display: 'flex',
          flexDirection: 'column',
          alignItems: 'center',
          justifyContent: 'center',
          gap: '0.75rem',
          padding: '2rem 0',
        }}
      >
        <CircularProgress size={24} />
        <Typography
          variant="bodyMedium"
          color="text.secondary"
        >
          {t('entities.projectContext.generateModal.generating', 'Generating project context...')}
        </Typography>
      </Box>
    ) : step === 'review' ? (
      <GenerateProjectContextReviewForm
        draft={draft}
        onChange={setDraft}
        onValidationChange={setIsDraftValid}
        hasExistingContent={hasExistingContent}
        existingContentLength={existingContentLength}
        applyMode={applyMode}
        onApplyModeChange={setApplyMode}
      />
    ) : (
      <Box sx={{ display: 'flex', flexDirection: 'column', minHeight: '16rem' }}>
        <TextField
          fullWidth
          multiline
          minRows={6}
          maxRows={10}
          placeholder={t(
            'entities.projectContext.generateModal.placeholder',
            'Describe your project: architecture, design decisions, workflows, terminology, constraints, coding standards, deployment process, or other important information.',
          )}
          value={description}
          onChange={(e) => setDescription(e.target.value)}
          variant="standard"
          slotProps={{ input: { disableUnderline: true } }}
        />
        {generateError && (
          <Alert severity="error" sx={{ marginTop: '0.5rem' }}>
            {generateErrorMessage(generateError)}
          </Alert>
        )}
      </Box>
    );

  const actions =
    step === 'loading' ? undefined : step === 'review' ? (
      <>
        <BaseBtn
          variant="secondary"
          onClick={handleBack}
        >
          {t('entities.projectContext.generateModal.backToPrompt', 'Back to prompt')}
        </BaseBtn>
        <BaseBtn
          variant="contained"
          color="primary"
          onClick={() => handleApprove()}
          disabled={!isDraftValid}
        >
          {t('entities.projectContext.generateModal.apply', 'Apply')}
        </BaseBtn>
      </>
    ) : (
      <>
        <BaseBtn
          variant="secondary"
          onClick={handleClose}
        >
          {t('entities.projectContext.generateModal.cancel', 'Cancel')}
        </BaseBtn>
        <BaseBtn
          variant="contained"
          color="primary"
          disabled={!description.trim()}
          onClick={() => void handleGenerate()}
        >
          {t('entities.projectContext.generateModal.generate', 'Generate')}
        </BaseBtn>
      </>
    );

  return (
    <BaseModal
      open={open}
      title={t('entities.projectContext.generateModal.title', 'Generate project context')}
      onClose={handleClose}
      content={content}
      actions={{ node: actions }}
    />
  );
}
