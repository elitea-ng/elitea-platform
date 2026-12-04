import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import Chip from '@mui/material/Chip';
import TextField from '@mui/material/TextField';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import { t } from '@/shared/i18n';
import { BaseSwitch } from '@/shared/ui/BaseSwitch';
import { BasicAccordion } from '@/shared/ui/BasicAccordion';
import { InfoLabelWithTooltip } from '@/shared/ui/InfoLabelWithTooltip';

import type { SkillFrontmatter, SkillRunSettings, SkillWriteInput } from '../model/types';

export interface SkillSettingsSectionProps {
  readonly value: SkillWriteInput;
  readonly onChange: (next: SkillWriteInput) => void;
  readonly disabled?: boolean;
  readonly unusedFrontmatterKeys?: readonly string[] | undefined;
}

function readBool(record: SkillFrontmatter | undefined, key: string, fallback: boolean): boolean {
  const val = record?.[key];
  return typeof val === 'boolean' ? val : fallback;
}

function readStr(record: SkillFrontmatter | undefined, key: string): string {
  const val = record?.[key];
  return typeof val === 'string' ? val : '';
}

function updateFrontmatterField(
  current: SkillFrontmatter | undefined,
  key: string,
  val: unknown,
): SkillFrontmatter {
  const next: Record<string, unknown> = { ...current };
  if (val === undefined || val === '') {
    delete next[key];
  } else {
    next[key] = val;
  }
  return next;
}

export function SkillSettingsSection({
  value,
  onChange,
  disabled = false,
  unusedFrontmatterKeys,
}: SkillSettingsSectionProps): ReactNode {
  const fm = value.frontmatter_json;
  const runSettings: SkillRunSettings = value.run_settings ?? {};
  const disableModelInvocation = readBool(fm, 'disable-model-invocation', false);
  const userInvocable = readBool(fm, 'user-invocable', true);
  const ignoreProjectContext = Boolean(runSettings.ignore_project_context);

  const patchFrontmatter = (key: string, nextVal: unknown): void => {
    onChange({
      ...value,
      frontmatter_json: updateFrontmatterField(fm, key, nextVal),
    });
  };

  const toggleIgnoreContext = (checked: boolean): void => {
    onChange({
      ...value,
      run_settings: { ...runSettings, ignore_project_context: checked },
    });
  };

  return (
    <Box sx={sectionWrapperSx} data-testid="skill-settings-section">
      <BasicAccordion
        defaultExpanded={false}
        uppercase={false}
        items={[
          {
            title: t('skills.settings.heading', 'Agent Skills spec & run settings'),
            content: (
              <Box sx={contentColumnSx}>
                <Box sx={toggleRowSx}>
                  <InfoLabelWithTooltip
                    label={t('skills.settings.disableModelInvocation', 'Disable model auto-invocation')}
                    tooltip={t(
                      'skills.settings.disableModelInvocationHint',
                      'When enabled, agents cannot auto-invoke this skill; users can still select it manually.',
                    )}
                  />
                  <BaseSwitch
                    checked={disableModelInvocation}
                    disabled={disabled}
                    aria-label={t('skills.settings.disableModelInvocation', 'Disable model auto-invocation')}
                    slotProps={{ input: { 'data-testid': 'skill-disable-model-invocation-switch' } as never }}
                    onChange={(_event, checked) => patchFrontmatter('disable-model-invocation', checked ? true : undefined)}
                  />
                </Box>

                <Box sx={toggleRowSx}>
                  <InfoLabelWithTooltip
                    label={t('skills.settings.userInvocable', 'User invocable (/ command)')}
                    tooltip={t(
                      'skills.settings.userInvocableHint',
                      'Controls whether users can trigger this skill explicitly via slash commands.',
                    )}
                  />
                  <BaseSwitch
                    checked={userInvocable}
                    disabled={disabled}
                    aria-label={t('skills.settings.userInvocable', 'User invocable (/ command)')}
                    slotProps={{ input: { 'data-testid': 'skill-user-invocable-switch' } as never }}
                    onChange={(_event, checked) => patchFrontmatter('user-invocable', checked ? undefined : false)}
                  />
                </Box>

                <Box sx={toggleRowSx}>
                  <InfoLabelWithTooltip
                    label={t('skills.settings.ignoreProjectContext', 'Ignore project context')}
                    tooltip={t(
                      'skills.settings.ignoreProjectContextHint',
                      'Skip appending shared workspace context when running this skill standalone.',
                    )}
                  />
                  <BaseSwitch
                    checked={ignoreProjectContext}
                    disabled={disabled}
                    aria-label={t('skills.settings.ignoreProjectContext', 'Ignore project context')}
                    slotProps={{ input: { 'data-testid': 'skill-ignore-project-context-switch' } as never }}
                    onChange={(_event, checked) => toggleIgnoreContext(checked)}
                  />
                </Box>

                <TextField
                  fullWidth
                  size="small"
                  label={t('skills.settings.argumentHint', 'Argument hint')}
                  placeholder="<target>"
                  value={readStr(fm, 'argument-hint')}
                  disabled={disabled}
                  onChange={(event) => patchFrontmatter('argument-hint', event.target.value)}
                  slotProps={{ htmlInput: { 'data-testid': 'skill-argument-hint-input' } }}
                />

                <Box sx={twoColGridSx}>
                  <TextField
                    fullWidth
                    size="small"
                    label={t('skills.settings.license', 'License')}
                    placeholder="Apache-2.0"
                    value={readStr(fm, 'license')}
                    disabled={disabled}
                    onChange={(event) => patchFrontmatter('license', event.target.value)}
                    slotProps={{ htmlInput: { 'data-testid': 'skill-license-input' } }}
                  />
                  <TextField
                    fullWidth
                    size="small"
                    label={t('skills.settings.compatibility', 'Compatibility')}
                    value={readStr(fm, 'compatibility')}
                    disabled={disabled}
                    onChange={(event) => patchFrontmatter('compatibility', event.target.value)}
                    slotProps={{ htmlInput: { maxLength: 500, 'data-testid': 'skill-compatibility-input' } }}
                  />
                </Box>

                <TextField
                  fullWidth
                  size="small"
                  label={t('skills.settings.allowedTools', 'Allowed tools')}
                  placeholder="Read Grep Bash(git:*)"
                  value={readStr(fm, 'allowed-tools')}
                  disabled={disabled}
                  onChange={(event) => patchFrontmatter('allowed-tools', event.target.value)}
                  slotProps={{ htmlInput: { 'data-testid': 'skill-allowed-tools-input' } }}
                />

                {unusedFrontmatterKeys && unusedFrontmatterKeys.length > 0 && (
                  <Box sx={preservedKeysSx} data-testid="skill-unused-frontmatter-keys">
                    <Typography variant="bodySmall" color="textSecondary">
                      {t(
                        'skills.settings.preservedKeys',
                        'Preserved custom frontmatter keys (kept on export):',
                      )}
                    </Typography>
                    <Box sx={chipRowSx}>
                      {unusedFrontmatterKeys.map((key) => (
                        <Chip key={key} size="small" label={key} />
                      ))}
                    </Box>
                  </Box>
                )}
              </Box>
            ),
          },
        ]}
      />
    </Box>
  );
}

const sectionWrapperSx: SxProps<Theme> = { mt: 2, maxWidth: 960 };
const contentColumnSx: SxProps<Theme> = { display: 'flex', flexDirection: 'column', gap: 1.5 };
const toggleRowSx: SxProps<Theme> = {
  display: 'flex',
  alignItems: 'center',
  justifyContent: 'space-between',
  gap: 1,
};
const twoColGridSx: SxProps<Theme> = {
  display: 'grid',
  gridTemplateColumns: '1fr 1fr',
  gap: 1.5,
};
const preservedKeysSx: SxProps<Theme> = (theme: Theme) => ({
  p: 1.5,
  borderRadius: theme.vars.shape.radiusMd,
  border: 1,
  borderColor: theme.vars.palette.role.border,
  backgroundColor: theme.vars.palette.role.surface,
  display: 'flex',
  flexDirection: 'column',
  gap: 1,
});
const chipRowSx: SxProps<Theme> = { display: 'flex', flexWrap: 'wrap', gap: 0.5 };
