import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';

import type { SkillScriptConfirmationDetail } from '@/entities/message/lib/wire';
import { t } from '@/shared/i18n';
import { ShortIds } from '@/shared/ui/IdText';

import {
  paramKeySx,
  paramListSx,
  paramRowSx,
  paramValueSx,
  primaryTextSx,
  sensitiveActionBlockSx,
} from './ChatHitlActions.styles';

function formatBoundedSha256(sha: string | null | undefined): string {
  const clean = typeof sha === 'string' ? sha.trim() : '';
  if (!clean) return '';
  return clean.length > 24 ? `${clean.slice(0, 16)}…${clean.slice(-8)}` : clean;
}

/** Provenance metadata block shown for untrusted cross-project skill scripts. */
export function SensitiveSkillProvenance({ detail }: { readonly detail: SkillScriptConfirmationDetail }): ReactNode {
  const boundedSha = formatBoundedSha256(detail.script_sha256);
  const artifacts = detail.input_artifacts ?? [];
  return (
    <Box data-testid="sensitive-skill-script-provenance" sx={sensitiveActionBlockSx}>
      <Typography variant="labelMedium" sx={primaryTextSx}>
        {t('features.chatMessages.hitl.untrustedSkillTitle', 'Untrusted cross-project skill execution')}
      </Typography>
      <Box sx={paramListSx}>
        <Box sx={paramRowSx}>
          <Typography variant="bodySmall" sx={paramKeySx}>
            {t('features.chatMessages.hitl.skillName', 'Skill')}:
          </Typography>
          <Typography variant="bodySmall" sx={paramValueSx}>
            {detail.skill_name || t('features.chatMessages.hitl.unknownSkill', 'Unknown skill')}
          </Typography>
        </Box>
        {detail.publisher_project_id !== undefined && (
          <Box sx={paramRowSx}>
            <Typography variant="bodySmall" sx={paramKeySx}>
              {t('features.chatMessages.hitl.publisherProject', 'Publisher project')}:
            </Typography>
            <Typography variant="bodySmall" sx={paramValueSx}>
              <ShortIds text={`#${detail.publisher_project_id}`} />
            </Typography>
          </Box>
        )}
        {detail.script_path && (
          <Box sx={paramRowSx}>
            <Typography variant="bodySmall" sx={paramKeySx}>
              {t('features.chatMessages.hitl.scriptPath', 'Script path')}:
            </Typography>
            <Typography variant="bodySmall" sx={paramValueSx}>
              {detail.script_path}
            </Typography>
          </Box>
        )}
        {boundedSha && (
          <Box sx={paramRowSx}>
            <Typography variant="bodySmall" sx={paramKeySx}>
              {t('features.chatMessages.hitl.scriptSha256', 'Script SHA-256')}:
            </Typography>
            <Typography data-testid="sensitive-skill-script-sha256" variant="bodySmall" sx={paramValueSx}>
              {boundedSha}
            </Typography>
          </Box>
        )}
        {artifacts.length > 0 && (
          <Box sx={paramRowSx}>
            <Typography variant="bodySmall" sx={paramKeySx}>
              {t('features.chatMessages.hitl.inputArtifacts', 'Input artifacts')}:
            </Typography>
            <Typography variant="bodySmall" sx={paramValueSx}>
              {artifacts.join(', ')}
            </Typography>
          </Box>
        )}
      </Box>
    </Box>
  );
}
