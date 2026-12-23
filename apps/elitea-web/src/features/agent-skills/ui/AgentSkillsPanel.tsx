import type { ReactNode } from 'react';
import { useState } from 'react';

import AddIcon from '@mui/icons-material/Add';
import Box from '@mui/material/Box';
import Tooltip from '@mui/material/Tooltip';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import { t } from '@/shared/i18n';
import { BaseBtn } from '@/shared/ui/BaseBtn';
import { BasicAccordion } from '@/shared/ui/BasicAccordion';

import { SkillDetachedError } from '../api/agentSkillsApi';
import { useAgentSkills, useSkillPicker } from '../model/useAgentSkills';
import { useReturnedSkill, type ReturnedSkillProblem } from '../model/useReturnedSkill';
import { AttachedSkillList } from './AttachedSkillList';
import { SkillPickerMenu } from './SkillPickerMenu';
import { wireId, type SkillId, type VersionId } from '@elitea/client-core/ids';

/**
 * The agent editor's SKILLS section.
 *
 * Production has it (`SKILLS` accordion, a `+ Skill` button, and the counter
 * "0/5 skills added."); this app could CREATE skills and never attach one, so
 * the whole Skills feature was write-only — a user could build a skill and had
 * no way to make an agent use it.
 *
 * The section is gated on a saved version. `entity_skill_mapping` is keyed by
 * `application_versions.id`, so there is no row to write before the agent has
 * been saved once. Rendering the picker over an unsaved draft would collect a
 * choice the attach call cannot honour, so the section says so instead.
 *
 * The skill's version is resolved HERE, not by the server: attach requires
 * `skill_version_id` and a skill whose attachment carries none is dropped at
 * run time (see `../api/agentSkillsApi.ts`). The list route returns the
 * skill's versions; the picker sends the first, which is the `base` version
 * every skill has.
 */
export interface AgentSkillsPanelProps {
  readonly projectId: string | undefined;
  /**
   * `application_versions.id` of the version open in the editor.
   *
   * A STRING, because that is what the version detail carries — the spec
   * describes it as "Numeric id serialized as string". The one conversion to a
   * number happens here, so no caller has to remember it.
   */
  readonly appVersionId: string | undefined;
  /** Read-only view (a public agent, or a viewer) hides the write controls. */
  readonly disabled?: boolean;
  /** "Create new" in the picker: the caller owns navigation. Absent, the item is not offered. */
  readonly onCreateNew?: (() => void) | undefined;
  /** Opens a skill in a new tab: the caller owns URL building (router basepath). Absent, no icon. */
  readonly onOpenSkill?: ((skillId: SkillId) => void) | undefined;
  /**
   * The skill New Skill created from "Create new" and came back with
   * (`?newSkillId=`, issue 3480). The panel attaches it once the version is
   * loaded, then calls `onReturnedSkillHandled` so the page can drop the param.
   */
  readonly returnedSkillId?: SkillId | undefined;
  readonly onReturnedSkillHandled?: (() => void) | undefined;
  readonly sx?: SxProps<Theme>;
}

/** Why the skill "Create new" came back with is not on the agent (issue 3480). */
function ReturnedSkillNotice({ problem }: { readonly problem: ReturnedSkillProblem | undefined }): ReactNode {
  if (problem === undefined) return null;
  return (
    <Typography
      role="alert"
      variant="bodySmall"
      data-testid="agent-returned-skill-notice"
    >
      {problem === 'full'
        ? t('features.agentSkills.returnedFull', 'The new skill was created but not attached: this agent already has the most skills it can take.')
        : t('features.agentSkills.returnedFailed', 'The new skill was created but could not be attached. Add it from + Skill.')}
    </Typography>
  );
}

/** Why a version switch did not happen: it must not look like nothing was tried (#4374). */
function SwitchFailedNotice({ error }: { readonly error: Error | null }): ReactNode {
  if (error === null) return null;
  return (
    <Typography
      role="alert"
      variant="bodySmall"
      data-testid="agent-skill-switch-failed"
    >
      {error instanceof SkillDetachedError
        ? error.message
        : t('features.agentSkills.switchFailed', 'The skill version could not be changed. Try again.')}
    </Typography>
  );
}

/**
 * + Skill. At the cap it is disabled, and a disabled button fires no pointer
 * events, so the tooltip that says why sits on a span around it (#3713).
 */
function AddSkillButton({
  isFull,
  disabled,
  onOpen,
}: {
  readonly isFull: boolean;
  readonly disabled: boolean;
  readonly onOpen: (anchor: HTMLElement) => void;
}): ReactNode {
  return (
    <Tooltip title={isFull ? t('features.agentSkills.full', 'Maximum number of skills reached') : ''}>
      <Box
        component="span"
        sx={addButtonWrapSx}
        data-testid="agent-add-skill-wrap"
        // A disabled button takes no focus: at the cap the wrapper does, so the
        // reason reaches keyboard and screen-reader users too.
        {...(isFull ? { tabIndex: 0, 'aria-label': t('features.agentSkills.full', 'Maximum number of skills reached') } : {})}
      >
        <BaseBtn
          variant="secondary"
          startIcon={<AddIcon />}
          disabled={disabled}
          data-testid="agent-add-skill-button"
          onClick={(event) => onOpen(event.currentTarget)}
        >
          {t('features.agentSkills.add', 'Skill')}
        </BaseBtn>
      </Box>
    </Tooltip>
  );
}

/** Split out of `AgentSkillsPanel` for its complexity budget. */
function canAttachSkill(disabled: boolean, versionId: VersionId | undefined, isFull: boolean): boolean {
  return !disabled && versionId !== undefined && !isFull;
}

export function AgentSkillsPanel({
  projectId,
  appVersionId,
  disabled = false,
  onCreateNew,
  onOpenSkill,
  returnedSkillId,
  onReturnedSkillHandled,
  sx,
}: AgentSkillsPanelProps): ReactNode {
  const [anchorEl, setAnchorEl] = useState<HTMLElement | null>(null);
  const [query, setQuery] = useState('');
  // An unparseable id is treated as no id at all: the section then says the
  // agent must be saved first, rather than issuing a request for version NaN.
  const numericVersionId = appVersionId === undefined ? undefined : wireId(appVersionId);
  const versionId = numericVersionId !== undefined && Number.isFinite(numericVersionId) ? numericVersionId : undefined;
  const skills = useAgentSkills(projectId, versionId);
  const picker = useSkillPicker(projectId, query, anchorEl !== null);
  const returnedProblem = useReturnedSkill({ projectId, versionId, skills, skillId: returnedSkillId, readOnly: disabled, onHandled: onReturnedSkillHandled });

  const canAttach = canAttachSkill(disabled, versionId, skills.isFull);

  // UI-DC-2: a deployment with skills switched off serves no skills route.
  // Hide the section: an always-empty "0/5" with an error helps nobody.
  if (skills.isUnavailable) return null;
  const attachedIds = new Set(skills.attached.map((skill) => skill.id));

  return (
    <BasicAccordion
      data-testid="agent-skills-section"
      showMode="left"
      {...(sx === undefined ? {} : { slotSx: { root: sx } })}
      items={[
        {
          title: t('features.agentSkills.title', 'SKILLS'),
          content: (
            <Box sx={containerSx}>
              {versionId === undefined ? (
                <Typography variant="bodySmall">
                  {t('features.agentSkills.saveFirst', 'Save this agent once before you attach a skill to it.')}
                </Typography>
              ) : (
                <>
                  {!disabled && (
                    <AddSkillButton
                      isFull={skills.isFull}
                      disabled={!canAttach || skills.attach.isPending}
                      onOpen={setAnchorEl}
                    />
                  )}
                  <AttachedSkillList
                    skills={skills.attached}
                    readOnly={disabled}
                    isDetaching={skills.isChanging}
                    onDetach={(skillId) => skills.detach.mutate(wireId(skillId))}
                    onOpenSkill={onOpenSkill}
                    projectId={projectId}
                    onSwitchVersion={(skill, toVersionId) =>
                      skills.switchVersion.mutate({
                        skillId: wireId(skill.id),
                        fromVersionId: skill.version_id,
                        toVersionId,
                      })
                    }
                  />
                  <Typography
                    variant="bodySmall"
                    data-testid="agent-skills-counter"
                  >
                    {t('features.agentSkills.counter', '{{attached}}/{{max}} skills added.', {
                      attached: skills.attached.length,
                      max: skills.max,
                    })}
                  </Typography>
                  <ReturnedSkillNotice problem={returnedProblem} />
                  <SwitchFailedNotice error={skills.switchVersion.error} />
                  {skills.isError && (
                    <Typography
                      role="alert"
                      variant="bodySmall"
                    >
                      {t('features.agentSkills.loadFailed', 'The attached skills could not be read.')}
                    </Typography>
                  )}
                </>
              )}
              <SkillPickerMenu
                anchorEl={anchorEl}
                query={query}
                onQueryChange={setQuery}
                options={picker.options}
                isLoading={picker.isLoading}
                attachedIds={attachedIds}
                onClose={() => setAnchorEl(null)}
                onCreateNew={
                  onCreateNew === undefined
                    ? undefined
                    : () => {
                        setAnchorEl(null);
                        onCreateNew();
                      }
                }
                onPick={(skillId, pickedVersionId) => {
                  setAnchorEl(null);
                  skills.attach.mutate({ skillId, skillVersionId: pickedVersionId });
                }}
              />
            </Box>
          ),
        },
      ]}
    />
  );
}

const containerSx: SxProps<Theme> = { display: 'flex', flexDirection: 'column', gap: '0.5rem' };
const addButtonWrapSx: SxProps<Theme> = { display: 'inline-flex', alignSelf: 'flex-start' };
