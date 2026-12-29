/**
 * "Add": one dialog for the two things a project adds here, a provider (the
 * address and key of a service) and a model (one thing that service runs, for
 * one purpose). Choosing one opens the create page already narrowed to that
 * kind, so the type list holds only what fits.
 */
import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import ButtonBase from '@mui/material/ButtonBase';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { BaseModal } from '@/shared/ui/BaseModal';

import { PURPOSES, type Purpose } from '../../lib/ai-configuration/providerModel';

import { purposeLabel } from './ModelsTable';
import type { AddKind } from './providerActions';
import { cardRadiusSx } from './providerStyles';

/** The `section` the create page filters its types by. */
type AddChoice = 'ai_credentials' | Purpose;

export interface AddDialogProps {
  readonly open: boolean;
  /** Which part leads: the one the person came for. */
  readonly kind: AddKind;
  /** Why adding is off, when it is (the deployment keeps models at the platform level). */
  readonly disabledReason: string | undefined;
  /** With no provider yet a model has nothing to attach to: the dialog offers only the provider. */
  readonly hasProviders: boolean;
  readonly onChoose: (choice: AddChoice) => void;
  readonly onClose: () => void;
}

function purposeHint(purpose: Purpose): string {
  switch (purpose) {
    case 'llm':
      return t('ai-providers.add.llmHint', 'Answers chats and runs agents.');
    case 'embedding':
      return t('ai-providers.add.embeddingHint', 'Turns content into vectors for search and indexing.');
    case 'image_generation':
      return t('ai-providers.add.imageHint', 'Makes images from a description.');
    case 'asr':
      return t('ai-providers.add.asrHint', 'Turns speech into text.');
    case 'tts':
      return t('ai-providers.add.ttsHint', 'Reads text aloud.');
  }
}

function Choice({ title, hint, disabled, onClick, testId }: {
  readonly title: string;
  readonly hint: string;
  readonly disabled: boolean;
  readonly onClick: () => void;
  readonly testId: string;
}): ReactNode {
  return (
    <ButtonBase
      onClick={onClick}
      disabled={disabled}
      data-testid={testId}
      sx={[{ display: 'block', width: '100%', textAlign: 'start', fontFamily: 'inherit', padding: 1.5, border: 1, borderColor: 'role.border', '&:hover': { backgroundColor: 'role.hover' } }, cardRadiusSx]}
    >
      <Typography variant="labelMedium" sx={{ color: 'role.text', display: 'block' }}>
        {title}
      </Typography>
      <Typography variant="bodySmall" sx={{ color: 'role.textMuted', display: 'block' }}>
        {hint}
      </Typography>
    </ButtonBase>
  );
}

export function AddDialog({ open, kind, disabledReason, hasProviders, onChoose, onClose }: AddDialogProps): ReactNode {
  const disabled = disabledReason !== undefined;
  const provider = (
    <Choice
      title={t('ai-providers.add.provider', 'Connect a provider')}
      hint={t('ai-providers.add.providerHint', 'The address and key of a service such as OpenAI, Anthropic or your own server.')}
      disabled={disabled}
      onClick={() => onChoose('ai_credentials')}
      testId="add-choice-provider"
    />
  );
  const models = (
    <Box sx={{ display: 'flex', flexDirection: 'column', gap: 1 }}>
      <Typography variant="labelMedium" sx={{ color: 'role.textMuted' }}>
        {t('ai-providers.add.modelHeading', 'Add a model to a provider')}
      </Typography>
      <Box sx={{ display: 'grid', gap: 1, gridTemplateColumns: 'repeat(2, minmax(0, 1fr))' }}>
        {PURPOSES.map((purpose) => (
          <Choice key={purpose} title={purposeLabel(purpose)} hint={purposeHint(purpose)} disabled={disabled} onClick={() => onChoose(purpose)} testId={`add-choice-${purpose}`} />
        ))}
      </Box>
    </Box>
  );
  return (
    <BaseModal
      open={open}
      title={t('ai-providers.add.title', 'Add to AI providers')}
      onClose={onClose}
      data-testid="add-dialog"
      content={
        <Box sx={{ display: 'flex', flexDirection: 'column', gap: 2 }}>
          {disabledReason === undefined ? null : (
            <Typography variant="bodySmall" role="note" sx={{ color: 'role.warning' }}>
              {disabledReason}
            </Typography>
          )}
          {hasProviders ? (
            <>
              {kind === 'model' ? models : provider}
              {kind === 'model' ? provider : models}
            </>
          ) : (
            <>
              {provider}
              <Typography variant="bodySmall" sx={{ color: 'role.textMuted' }}>
                {t('ai-providers.add.noProviderYet', 'Connect a provider first. Models are added to a provider.')}
              </Typography>
            </>
          )}
        </Box>
      }
    />
  );
}
