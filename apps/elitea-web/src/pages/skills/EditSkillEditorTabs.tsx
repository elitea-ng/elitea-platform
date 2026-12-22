import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import type { SxProps, Theme } from '@mui/material/styles';

import {
  SkillFilesTab,
  SkillForm,
  SkillSettingsSection,
  type SkillIconControl,
  type SkillRecord,
  type SkillWriteInput,
} from '@/features/skills';
import { t } from '@/shared/i18n';
import { BaseTab } from '@/shared/ui/BaseTab';
import { BaseTabs } from '@/shared/ui/BaseTabs';

import { SkillAiEditButton } from './SkillAiEditButton';

function isVersionLocked(saving: boolean, skill: SkillRecord, versionId: string | undefined): boolean {
  const shown = versionId === undefined ? skill.version_details : skill.versions?.find((v) => String(v.id) === versionId);
  return saving || shown?.status === 'published';
}

export interface EditSkillEditorTabsProps {
  readonly editorTab: 'instructions' | 'files';
  readonly onTabChange: (next: 'instructions' | 'files') => void;
  readonly projectId: string;
  readonly skillId: string;
  readonly skill: SkillRecord;
  readonly versionId: string | undefined;
  readonly value: SkillWriteInput;
  readonly onChange: (next: SkillWriteInput) => void;
  readonly saving: boolean;
  readonly showErrors: boolean;
  readonly iconControl: SkillIconControl | undefined;
  readonly canUpdateFiles: boolean;
}

export function EditSkillEditorTabs({
  editorTab,
  onTabChange,
  projectId,
  skillId,
  skill,
  versionId,
  value,
  onChange,
  saving,
  showErrors,
  iconControl,
  canUpdateFiles,
}: EditSkillEditorTabsProps): ReactNode {
  const fileCount = skill.version_details?.files?.length ?? 0;
  const versionReadOnly = isVersionLocked(saving, skill, versionId);
  const filesReadOnly = isVersionLocked(false, skill, versionId) || !canUpdateFiles;
  return (
    <>
      <Box sx={tabsBarSx}>
        <BaseTabs value={editorTab} onChange={(_event, next: 'instructions' | 'files') => onTabChange(next)}>
          <BaseTab
            value="instructions"
            label={t('skills.edit.instructionsTab', 'Instructions & settings')}
            data-testid="skill-editor-tab-instructions"
          />
          <BaseTab
            value="files"
            label={t('skills.edit.filesTab', 'Files ({{count}})', { count: fileCount })}
            data-testid="skill-editor-tab-files"
          />
        </BaseTabs>
      </Box>
      <Box sx={contentSx}>
        <Box sx={formPaneSx}>
          {editorTab === 'instructions' ? (
            <>
              <SkillForm
                value={value}
                onChange={onChange}
                disabled={saving}
                showErrors={showErrors}
                icon={iconControl}
                savedName={skill.name}
                aiEditSlot={
                  <SkillAiEditButton projectId={projectId} value={value} onChange={onChange} disabled={versionReadOnly} />
                }
              />
              <SkillSettingsSection
                value={value}
                onChange={onChange}
                disabled={versionReadOnly}
                unusedFrontmatterKeys={skill.unused_frontmatter_keys}
              />
            </>
          ) : (
            <SkillFilesTab
              projectId={projectId}
              skillId={skillId}
              versionId={versionId}
              manifestSha256={skill.version_details?.manifest_sha256}
              readOnly={filesReadOnly}
            />
          )}
        </Box>
      </Box>
    </>
  );
}

const tabsBarSx: SxProps<Theme> = (theme: Theme) => ({
  px: 3,
  borderBottom: 1,
  borderColor: theme.vars.palette.role.border,
});
const contentSx: SxProps<Theme> = { flex: 1, minHeight: 0, display: 'grid', gridTemplateColumns: '1fr' };
const formPaneSx: SxProps<Theme> = (theme: Theme) => ({ overflowY: 'auto', padding: theme.spacing(3) });
