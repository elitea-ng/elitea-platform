import type { ReactNode } from 'react';
import { useState } from 'react';

import TextField from '@mui/material/TextField';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';

import type { AgentSkill } from '../api/agentSkillsApi';
import { AttachedSkillRow } from './AttachedSkillRow';
import type { SkillId, VersionId } from '@elitea/client-core/ids';

/** More attached skills than this and the list gets a search box (v1 ATTACHED_SKILLS_SEARCH_THRESHOLD, #3712). */
export const ATTACHED_SKILLS_SEARCH_THRESHOLD = 8;

/** The attached skills whose name or description holds `query`, case ignored. A blank query keeps them all. */
export function filterAttachedSkills(skills: readonly AgentSkill[], query: string): readonly AgentSkill[] {
  const needle = query.trim().toLowerCase();
  if (needle === '') return skills;
  return skills.filter(
    (skill) => skill.name.toLowerCase().includes(needle) || (skill.description ?? '').toLowerCase().includes(needle),
  );
}

export interface AttachedSkillListProps {
  readonly skills: readonly AgentSkill[];
  readonly readOnly: boolean;
  readonly isDetaching: boolean;
  readonly onDetach: (skillId: SkillId) => void;
  readonly onOpenSkill?: ((skillId: SkillId) => void) | undefined;
  readonly projectId?: string | undefined;
  /** Moves a skill to another version; absent, the version is read-only. */
  readonly onSwitchVersion?: ((skill: AgentSkill, toVersionId: VersionId) => void) | undefined;
}

/**
 * The attached skills of the agent editor's SKILLS section. Past
 * ATTACHED_SKILLS_SEARCH_THRESHOLD a search box filters them by name and
 * description; the section's counter keeps counting every attached skill.
 */
export function AttachedSkillList({ skills, readOnly, isDetaching, onDetach, onOpenSkill, projectId, onSwitchVersion }: AttachedSkillListProps): ReactNode {
  const [query, setQuery] = useState('');
  const searchable = skills.length > ATTACHED_SKILLS_SEARCH_THRESHOLD;
  // The box goes away at the threshold; so does its text, or it would come
  // back already filtering when the list grows again.
  if (!searchable && query !== '') setQuery('');
  const shown = searchable ? filterAttachedSkills(skills, query) : skills;

  return (
    <>
      {searchable && (
        <TextField
          size="small"
          value={query}
          placeholder={t('features.agentSkills.searchAttached', 'Search attached skills')}
          onChange={(event) => setQuery(event.target.value)}
          slotProps={{
            htmlInput: {
              'data-testid': 'agent-attached-skill-search',
              'aria-label': t('features.agentSkills.searchAttached', 'Search attached skills'),
            },
          }}
          fullWidth
        />
      )}
      {shown.map((skill) => (
        <AttachedSkillRow
          key={skill.id}
          skill={skill}
          onOpen={onOpenSkill === undefined ? undefined : () => onOpenSkill(skill.id)}
          onDetach={readOnly ? undefined : () => onDetach(skill.id)}
          isDetaching={isDetaching}
          projectId={projectId}
          onSwitchVersion={
            readOnly || onSwitchVersion === undefined ? undefined : (toVersionId) => onSwitchVersion(skill, toVersionId)
          }
        />
      ))}
      {searchable && shown.length === 0 && (
        <Typography
          variant="bodySmall"
          data-testid="agent-attached-skill-no-match"
        >
          {t('features.agentSkills.noAttachedMatch', 'No attached skills match your search.')}
        </Typography>
      )}
    </>
  );
}
