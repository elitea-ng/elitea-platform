/**
 * The template dialog's participant picker: one tab per kind (agents, pipelines, toolkits, MCPs, skills), a name
 * search, and a checkbox per row. The chosen participants are the dialog's state; the picker only reads and toggles.
 */
import { memo, useState } from 'react';

import Box from '@mui/material/Box';
import LinearProgress from '@mui/material/LinearProgress';
import Tab from '@mui/material/Tab';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { BaseCheckbox } from '@/shared/ui/BaseCheckbox';
import { BaseTabs } from '@/shared/ui/BaseTabs';
import { SimpleSearchBar } from '@/shared/ui/SimpleSearchBar';

import { useTemplateCandidates, type TemplateCandidate, type TemplateKind } from '../model/useTemplateCandidates';

const TEMPLATE_KINDS: readonly TemplateKind[] = ['agent', 'pipeline', 'toolkit', 'mcp', 'skill'];

/** The tab's name for one kind. */
function kindLabel(kind: TemplateKind): string {
  if (kind === 'agent') return t('chatTemplates.kind.agent', 'Agents');
  if (kind === 'pipeline') return t('chatTemplates.kind.pipeline', 'Pipelines');
  if (kind === 'toolkit') return t('chatTemplates.kind.toolkit', 'Toolkits');
  if (kind === 'mcp') return t('chatTemplates.kind.mcp', 'MCPs');
  return t('chatTemplates.kind.skill', 'Skills');
}

export interface TemplateParticipantPickerProps {
  readonly projectId: string;
  readonly isChosen: (candidate: TemplateCandidate) => boolean;
  readonly onToggle: (candidate: TemplateCandidate) => void;
  /** The template holds its most; an unchosen row cannot be added. */
  readonly full: boolean;
}

export const TemplateParticipantPicker = memo(function TemplateParticipantPicker({ projectId, isChosen, onToggle, full }: TemplateParticipantPickerProps) {
  const [kind, setKind] = useState<TemplateKind>('agent');
  const [query, setQuery] = useState('');
  const candidates = useTemplateCandidates(projectId, kind, query);
  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', gap: 1 }} data-testid="chat-template-picker">
      <BaseTabs value={kind} onChange={(_event, next: TemplateKind) => setKind(next)} variant="scrollable" scrollButtons="auto">
        {TEMPLATE_KINDS.map((entry) => (
          <Tab key={entry} value={entry} label={kindLabel(entry)} data-testid={`chat-template-tab-${entry}`} />
        ))}
      </BaseTabs>
      <SimpleSearchBar
        value={query}
        onChange={setQuery}
        onClear={() => setQuery('')}
        placeholder={t('chatTemplates.search', 'Search by name')}
        aria-label={t('chatTemplates.search', 'Search by name')}
      />
      {candidates.isLoading ? <LinearProgress /> : null}
      <Box component="ul" sx={{ listStyle: 'none', m: 0, p: 0, maxHeight: 240, overflowY: 'auto' }} data-testid="chat-template-candidates">
        {candidates.items.map((candidate) => {
          const chosen = isChosen(candidate);
          return (
            <Box component="li" key={`${candidate.kind}-${String(candidate.id)}`} sx={{ display: 'flex', alignItems: 'center', gap: 1 }}>
              <BaseCheckbox
                checked={chosen}
                disabled={!chosen && full}
                onChange={() => onToggle(candidate)}
                aria-label={candidate.name}
              />
              <Typography variant="bodyMedium" sx={{ color: 'role.text' }}>
                {candidate.name}
              </Typography>
            </Box>
          );
        })}
        {!candidates.isLoading && candidates.items.length === 0 ? (
          <Typography variant="bodySmall" sx={{ color: 'role.text' }} data-testid="chat-template-no-candidates">
            {candidates.isError ? t('chatTemplates.candidatesError', 'The list could not be read.') : t('chatTemplates.noCandidates', 'Nothing matches.')}
          </Typography>
        ) : null}
      </Box>
    </Box>
  );
});
