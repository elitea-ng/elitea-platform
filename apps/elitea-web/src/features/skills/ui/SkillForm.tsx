import type { ChangeEvent, ReactNode } from 'react';
import { useMemo, useState } from 'react';

import AutoAwesomeIcon from '@mui/icons-material/AutoAwesome';
import ImageOutlinedIcon from '@mui/icons-material/ImageOutlined';
import Box from '@mui/material/Box';
import TextField from '@mui/material/TextField';
import Tooltip from '@mui/material/Tooltip';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import { t } from '@/shared/i18n';
import { BaseBtn } from '@/shared/ui/BaseBtn';
import { CharacterCounter } from '@/shared/ui/CharacterCounter';
import { Markdown } from '@/shared/ui/Markdown';

import type { SkillIconMeta } from '../api/skillIconApi';
import type { SkillHeaderConflict } from '../lib/skillImport';
import { liftSkillHeader, stripFrontmatter } from '../lib/skillImport';
import {
  publishShortfall,
  SKILL_DESCRIPTION_MAX_LENGTH,
  SKILL_DESCRIPTION_PUBLISH_MIN_LENGTH,
  SKILL_INSTRUCTIONS_MAX_LENGTH,
  SKILL_INSTRUCTIONS_PUBLISH_MIN_LENGTH,
  SKILL_NAME_MAX_LENGTH,
  validateSkill,
} from '../lib/skillValidation';
import type { SkillWriteInput } from '../model/types';
import { SkillHeaderNotice } from './SkillHeaderNotice';
import { SkillIconDialog } from './SkillIconDialog';
import { SkillTagsInput } from './SkillTagsInput';

/**
 * The icon control's binding. Absent means the skill has no version to bind an
 * icon TO — a skill being created, or the AI-generation preview — and the
 * button then says so instead of opening a picker that could not save.
 */
export interface SkillIconControl {
  readonly projectId: string;
  /** The skill VERSION the icon binds to; the PUT addresses it by id. */
  readonly versionId: string;
  readonly iconMeta: SkillIconMeta | null;
  readonly onIconChange: (iconMeta: SkillIconMeta | null) => void;
}

export interface SkillFormProps {
  readonly value: SkillWriteInput;
  readonly onChange: (value: SkillWriteInput) => void;
  readonly disabled?: boolean;
  readonly showErrors?: boolean;
  readonly onGenerate?: () => void;
  /** "Edit with AI" trigger (#2104), rendered beside Generate. The slot gates itself. */
  readonly aiEditSlot?: ReactNode;
  readonly icon?: SkillIconControl | undefined;
}

type FieldName = 'name' | 'description';

interface SkillFormHeaderProps {
  readonly disabled: boolean;
  readonly onGenerate: (() => void) | undefined;
  readonly aiEditSlot: ReactNode;
}

function SkillFormHeader({ disabled, onGenerate, aiEditSlot }: SkillFormHeaderProps): ReactNode {
  return (
    <Box sx={headingRowSx}>
      <Typography variant="headingSmall">{t('skills.form.general', 'General')}</Typography>
      <Box sx={headerActionsSx}>
        {aiEditSlot}
        {onGenerate && (
          <BaseBtn
            variant="secondary"
            startIcon={<AutoAwesomeIcon />}
            disabled={disabled}
            onClick={onGenerate}
          >
            {t('skills.form.generate', 'Generate with AI')}
          </BaseBtn>
        )}
      </Box>
    </Box>
  );
}

/**
 * The publish minimum of one field, as a live hint (issue 3398). Saving does
 * not need it, so it is a hint and never an error: it names the minimum the
 * publish check applies and the current count, and goes away once the field
 * meets it. A read-only form shows none: there is nothing the reader can do
 * about it there.
 */
function PublishMinimumHint({
  value,
  min,
  testId,
  disabled,
}: {
  readonly value: string;
  readonly min: number;
  readonly testId: string;
  readonly disabled: boolean;
}): ReactNode {
  const shortfall = publishShortfall(value, min);
  if (shortfall === undefined || disabled) return null;
  return (
    <Typography
      variant="bodySmall"
      sx={publishHintSx}
      data-testid={testId}
    >
      {t('skills.form.publishMinimum', 'At least {{min}} characters to publish (currently {{current}}).', {
        min: shortfall.min,
        current: shortfall.current,
      })}
    </Typography>
  );
}

/**
 * SkillIconButton — the control that was disabled behind a "coming soon"
 * tooltip until the `/upload_skill_icon` route family existed. It is enabled
 * exactly when there is a version to bind an icon to; the create form still
 * has none, and it says why rather than opening a picker whose save would 404.
 */
function SkillIconButton({
  icon,
  disabled,
  skillName,
}: {
  readonly icon: SkillIconControl | undefined;
  readonly disabled: boolean;
  readonly skillName: string;
}): ReactNode {
  const [open, setOpen] = useState(false);

  const button = (
    <BaseBtn
      variant="secondary"
      startIcon={
        icon?.iconMeta?.url ? (
          <Box
            component="img"
            src={icon.iconMeta.url}
            alt=""
            sx={iconPreviewSx}
          />
        ) : (
          <ImageOutlinedIcon />
        )
      }
      disabled={disabled || icon === undefined}
      onClick={() => { setOpen(true); }}
      data-testid="skill-icon-button"
    >
      {t('skills.form.icon', 'Icon')}
    </BaseBtn>
  );

  if (icon === undefined) {
    return (
      <Tooltip title={t('skills.form.iconNeedsSave', 'Save the skill first to give it a custom icon.')}>
        <span>{button}</span>
      </Tooltip>
    );
  }

  return (
    <>
      {button}
      <SkillIconDialog
        open={open}
        onClose={() => { setOpen(false); }}
        projectId={icon.projectId}
        versionId={icon.versionId}
        skillName={skillName}
        selectedIcon={icon.iconMeta}
        onIconSelect={icon.onIconChange}
      />
    </>
  );
}

export function SkillForm({
  value,
  onChange,
  disabled = false,
  showErrors = false,
  onGenerate,
  aiEditSlot,
  icon,
}: SkillFormProps): ReactNode {
  const [preview, setPreview] = useState(false);
  const errors = useMemo(() => validateSkill(value), [value]);

  const [headerConflicts, setHeaderConflicts] = useState<readonly SkillHeaderConflict[]>([]);

  const changeField = (field: FieldName) => (event: ChangeEvent<HTMLInputElement>): void => {
    onChange({ ...value, [field]: event.target.value });
  };

  // #3698: a SKILL.md pasted (or typed) into Instructions brings its header
  // with it. The header is lifted out into Name, Description, tags and the
  // version frontmatter; a Name or Description the user already typed is kept,
  // and the header's differing value is offered by SkillHeaderNotice.
  const changeInstructions = (event: ChangeEvent<HTMLInputElement>): void => {
    const next = { ...value, instructions: event.target.value };
    const lifted = liftSkillHeader(next);
    if (!lifted) {
      onChange(next);
      return;
    }
    setHeaderConflicts(lifted.conflicts);
    onChange(lifted.value);
  };

  // A conflict is offered only while its field still holds the value that was
  // kept: editing the field, or the form moving to another record, retires it.
  const activeConflicts = headerConflicts.filter((conflict) => value[conflict.field] === conflict.keptValue);

  const applyHeaderConflicts = (): void => {
    let next = value;
    for (const conflict of activeConflicts) next = { ...next, [conflict.field]: conflict.headerValue };
    setHeaderConflicts([]);
    onChange(next);
  };

  return (
    <Box sx={containerSx}>
      <SkillFormHeader
        disabled={disabled}
        onGenerate={onGenerate}
        aiEditSlot={aiEditSlot}
      />
      <Box sx={nameRowSx}>
        <SkillIconButton
          icon={icon}
          disabled={disabled}
          skillName={value.name}
        />
        <TextField
          fullWidth
          required
          label={t('skills.form.name', 'Name')}
          value={value.name}
          onChange={changeField('name')}
          disabled={disabled}
          error={showErrors && errors.name !== undefined}
          helperText={showErrors ? errors.name : undefined}
          slotProps={{ htmlInput: { 'data-testid': 'skill-name-input' } }}
        />
      </Box>
      <CharacterCounter
        value={value.name}
        maxLength={SKILL_NAME_MAX_LENGTH}
      />
      <TextField
        fullWidth
        required
        multiline
        minRows={2}
        label={t('skills.form.description', 'Description')}
        value={value.description}
        onChange={changeField('description')}
        disabled={disabled}
        error={showErrors && errors.description !== undefined}
        helperText={showErrors ? errors.description : undefined}
        slotProps={{
          htmlInput: { 'data-testid': 'skill-description-input' },
        }}
      />
      <CharacterCounter
        value={value.description}
        maxLength={SKILL_DESCRIPTION_MAX_LENGTH}
      />
      <PublishMinimumHint
        value={value.description}
        min={SKILL_DESCRIPTION_PUBLISH_MIN_LENGTH}
        testId="skill-description-publish-minimum"
        disabled={disabled}
      />
      <SkillTagsInput
        value={value.tags}
        onChange={(tags) => {
          onChange({ ...value, tags });
        }}
        disabled={disabled}
      />
      <Box sx={headingRowSx}>
        <Typography variant="headingSmall">{t('skills.form.instructions', 'Instructions')}</Typography>
        <BaseBtn
          variant="secondary"
          disabled={disabled && !preview}
          onClick={() => {
            setPreview((current) => !current);
          }}
        >
          {preview ? t('skills.form.edit', 'Edit') : t('skills.form.preview', 'Preview')}
        </BaseBtn>
      </Box>
      {preview ? (
        <Box
          sx={previewSx}
          data-testid="skill-instructions-preview"
        >
          <Markdown>{stripFrontmatter(value.instructions)}</Markdown>
        </Box>
      ) : (
        <>
          <TextField
            fullWidth
            required
            multiline
            minRows={12}
            label={t('skills.form.instructions', 'Instructions')}
            value={value.instructions}
            onChange={changeInstructions}
            disabled={disabled}
            error={showErrors && errors.instructions !== undefined}
            helperText={showErrors ? errors.instructions : undefined}
            slotProps={{
              htmlInput: {
                maxLength: SKILL_INSTRUCTIONS_MAX_LENGTH,
                'data-testid': 'skill-instructions-input',
              },
            }}
          />
          <SkillHeaderNotice
            conflicts={activeConflicts}
            onApply={applyHeaderConflicts}
            onDismiss={() => {
              setHeaderConflicts([]);
            }}
          />
          <CharacterCounter
            value={value.instructions}
            maxLength={SKILL_INSTRUCTIONS_MAX_LENGTH}
          />
          <PublishMinimumHint
            value={value.instructions}
            min={SKILL_INSTRUCTIONS_PUBLISH_MIN_LENGTH}
            testId="skill-instructions-publish-minimum"
            disabled={disabled}
          />
        </>
      )}
    </Box>
  );
}

const publishHintSx: SxProps<Theme> = { color: 'role.textMuted' };
const iconPreviewSx: SxProps<Theme> = {
  width: '1.25rem',
  height: '1.25rem',
  borderRadius: 'var(--el-shape-radiusPill, 9999px)',
  objectFit: 'cover',
};
const containerSx: SxProps<Theme> = (theme: Theme) => ({
  display: 'flex',
  flexDirection: 'column',
  gap: theme.spacing(1.5),
  maxWidth: '60rem',
});
const headingRowSx: SxProps<Theme> = {
  display: 'flex',
  alignItems: 'center',
  justifyContent: 'space-between',
  gap: 1,
};
const headerActionsSx: SxProps<Theme> = { display: 'flex', alignItems: 'center', gap: 1 };
const nameRowSx: SxProps<Theme> = { display: 'flex', alignItems: 'center', gap: 1 };
const previewSx: SxProps<Theme> = (theme: Theme) => ({
  minHeight: '12rem',
  padding: theme.spacing(2),
  border: `0.0625rem solid ${theme.vars.palette.border.lines}`,
  borderRadius: theme.vars.shape.radiusMd,
  backgroundColor: theme.vars.palette.background.secondary,
});
