import type { ReactNode } from 'react';
import { useState } from 'react';

import ExpandMoreIcon from '@mui/icons-material/ExpandMore';
import Button from '@mui/material/Button';
import ListSubheader from '@mui/material/ListSubheader';
import Menu from '@mui/material/Menu';
import MenuItem from '@mui/material/MenuItem';
import Typography from '@mui/material/Typography';
import { useQuery } from '@tanstack/react-query';

import { t } from '@/shared/i18n';

import { fetchSkillVersions, type AgentSkill } from '../api/agentSkillsApi';
import { wireId, type VersionId } from '@elitea/client-core/ids';

export interface SkillVersionSwitchProps {
  readonly projectId: string;
  readonly skill: AgentSkill;
  /** Absent in a read-only view: the version is shown, not switchable. */
  readonly onSwitch: ((toVersionId: VersionId) => void) | undefined;
  readonly disabled: boolean;
}

/**
 * The version an agent has a skill attached at, and, for an editor, the list of
 * the skill's versions to move it to (#4374). Two agents can hold the same skill
 * at different versions, because the attachment carries its own version id.
 * The list is read when the menu opens, not for every card on every render.
 */
export function SkillVersionSwitch({ projectId, skill, onSwitch, disabled }: SkillVersionSwitchProps): ReactNode {
  const [anchorEl, setAnchorEl] = useState<HTMLElement | null>(null);
  const versions = useQuery({
    queryKey: ['agent-skill-versions', projectId, skill.id],
    queryFn: () => fetchSkillVersions(projectId, wireId(skill.id)),
    enabled: anchorEl !== null,
    // A version made or removed elsewhere must show the next time the menu opens.
    staleTime: 0,
  });
  if (skill.version_name === undefined || skill.version_name === '') return null;
  // An attachment with no version id cannot be put back after a failed switch, so it is not switchable.
  if (onSwitch === undefined || skill.version_id === undefined) {
    return (
      <Typography
        variant="bodySmall"
        color="role.text"
        data-testid={`agent-skill-version-${String(skill.id)}`}
      >
        {skill.version_name}
      </Typography>
    );
  }
  return (
    <>
      <Button
        size="small"
        color="tertiary"
        disabled={disabled}
        endIcon={<ExpandMoreIcon />}
        data-testid={`agent-skill-version-${String(skill.id)}`}
        aria-label={t('features.agentSkills.versionAria', 'Skill version: {{name}}', { name: skill.version_name })}
        onClick={(event) => setAnchorEl(event.currentTarget)}
      >
        {skill.version_name}
      </Button>
      <Menu
        anchorEl={anchorEl}
        open={anchorEl !== null}
        onClose={() => setAnchorEl(null)}
      >
        <ListSubheader>{t('features.agentSkills.versions', 'Versions')}</ListSubheader>
        {(versions.data ?? []).map((version) => (
          <MenuItem
            key={version.id}
            selected={version.id === skill.version_id}
            data-testid={`agent-skill-version-option-${String(skill.id)}-${String(version.id)}`}
            onClick={() => {
              setAnchorEl(null);
              if (version.id !== skill.version_id) onSwitch(version.id);
            }}
          >
            {version.name}
          </MenuItem>
        ))}
        {versions.isError && (
          <MenuItem onClick={() => void versions.refetch()}>
            {t('features.agentSkills.versionsError', 'Versions could not be loaded. Try again.')}
          </MenuItem>
        )}
        {versions.data === undefined && !versions.isError && (
          <MenuItem disabled>{t('features.agentSkills.versionsLoading', 'Loading versions...')}</MenuItem>
        )}
      </Menu>
    </>
  );
}
