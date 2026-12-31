import type { ReactNode } from 'react';
import { useEffect, useState } from 'react';

import Box from '@mui/material/Box';
import FormControlLabel from '@mui/material/FormControlLabel';
import MenuItem from '@mui/material/MenuItem';
import Select from '@mui/material/Select';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import { t } from '@/shared/i18n';
import { BaseBtn } from '@/shared/ui/BaseBtn';
import { BaseCheckbox } from '@/shared/ui/BaseCheckbox/BaseCheckbox';
import { BaseModal } from '@/shared/ui/BaseModal';

import { isStandaloneFork, type ForkKind } from '../lib/forkKind';
import type { ForkPreview } from '../lib/forkPreview';
import type { ForkReport } from '../lib/forkReport';

/**
 * "Fork parameters" — the dialog production shows for VERSION → Fork
 * (measured read-only 2026-09-06: a PROJECT select, a MAIN ENTITY summary
 * with the name and type, a "Show details" disclosure, and Cancel / Fork with
 * Fork disabled until a project is chosen).
 *
 * The project list is a PROP, not a query. `useProjectOptions` lives in
 * `widgets/sidebar`, and a `features/` slice may not import a widget
 * (`no-upward-from-features`). The page that mounts this dialog is above both
 * layers and already has the list, so it passes it down — the same route
 * `pages/agents` takes for every other cross-layer value.
 */
export interface ForkTargetProject {
  readonly id: string;
  readonly name: string;
}

export interface ForkEntityDialogProps {
  readonly open: boolean;
  readonly entityName: string;
  /** Shown as production shows "Type: agent". A skill or a toolkit fork carries only itself. */
  readonly entityType: ForkKind;
  /** The project the entity lives in. It is never a target: a fork into it is not supported. */
  readonly sourceProjectId: string | undefined;
  readonly projects: readonly ForkTargetProject[];
  /** The permissions of the projects are still being read, so the list may grow. */
  readonly projectsChecking?: boolean | undefined;
  /** What the fork carries, read from the fork document when the dialog opened. */
  readonly preview: ForkPreview | undefined;
  readonly previewLoading: boolean;
  /** The read of the fork document failed. Fork stays off until a new read works. */
  readonly previewFailed: boolean;
  readonly onRetryPreview: () => void;
  readonly isForking: boolean;
  readonly error: string | undefined;
  /** Set once the fork answered: the dialog then shows "Fork Complete" in place of the form. */
  readonly report?: ForkReport | undefined;
  readonly onClose: () => void;
  /** `droppedSkills` holds the ids of the skills that the user unticked. */
  readonly onFork: (targetProjectId: string, droppedSkills: ReadonlySet<string>) => void;
  /** "Got it": the page opens the copy in the target project. */
  readonly onOpenCopy: () => void;
}

export function ForkEntityDialog(props: ForkEntityDialogProps): ReactNode {
  if (props.report !== undefined) return <ForkCompleteView report={props.report} open={props.open} onDone={props.onOpenCopy} onClose={props.onClose} />;
  return <ForkFormView dialog={props} />;
}

function ForkFormView({ dialog }: { readonly dialog: ForkEntityDialogProps }): ReactNode {
  const {
    open,
    entityName,
    entityType,
    sourceProjectId,
    projects,
    projectsChecking = false,
    preview,
    previewLoading,
    previewFailed,
    onRetryPreview,
    isForking,
    error,
    onClose,
    onFork,
  } = dialog;
  // No project is chosen when the dialog opens, and the source project is not accepted.
  const [targetProjectId, setTargetProjectId] = useState('');
  const [dropped, setDropped] = useState<ReadonlySet<string>>(new Set());

  useEffect(() => {
    if (open) {
      setTargetProjectId('');
      setDropped(new Set());
    }
  }, [open]);

  // The source project is never a target: filtered once, for the list and for the empty-state test.
  const available = projects.filter((project) => project.id !== sourceProjectId);
  const chosen = available.some((project) => project.id === targetProjectId);
  const toggleSkill = (id: string): void =>
    setDropped((current) => {
      const next = new Set(current);
      if (next.has(id)) next.delete(id);
      else next.add(id);
      return next;
    });

  return (
    <BaseModal
      open={open}
      title={t('features.agentLifecycle.fork.title', 'Fork parameters')}
      data-testid="fork-entity-dialog"
      onClose={onClose}
      onConfirm={() => {
        if (chosen) onFork(targetProjectId, dropped);
      }}
      actions={{
        confirmText: t('features.agentLifecycle.fork.confirm', 'Fork'),
        confirming: isForking,
        confirmDisabled: !chosen || preview === undefined,
      }}
      content={
        <Box sx={contentSx}>
          <Typography variant="labelMedium">{t('features.agentLifecycle.fork.project', 'PROJECT')}</Typography>
          <Select
            displayEmpty
            value={chosen ? targetProjectId : ''}
            onChange={(event) => setTargetProjectId(event.target.value)}
            data-testid="fork-target-project"
            fullWidth
          >
            <MenuItem value="">{t('features.agentLifecycle.fork.selectProject', 'Select project')}</MenuItem>
            {available.map((project) => (
              <MenuItem
                key={project.id}
                value={project.id}
              >
                {project.name}
              </MenuItem>
            ))}
          </Select>
          {projectsChecking && (
            <Typography variant="bodySmall" data-testid="fork-projects-checking">
              {t('features.agentLifecycle.fork.checking', 'Checking the projects where you can create.')}
            </Typography>
          )}
          {!projectsChecking && available.length === 0 && (
            <Typography variant="bodySmall" data-testid="fork-no-projects">
              {t('features.agentLifecycle.fork.noProjects', 'You cannot create in any other project, so there is nowhere to copy to.')}
            </Typography>
          )}
          <Typography variant="labelMedium">{t('features.agentLifecycle.fork.mainEntity', 'MAIN ENTITY')}</Typography>
          <Typography
            variant="bodyMedium"
            data-testid="fork-entity-name"
          >
            {entityName}
          </Typography>
          <Typography
            variant="bodySmall"
          >
            {t('features.agentLifecycle.fork.entityType', 'Type')}: {entityType}
          </Typography>
          {previewLoading && (
            <Typography variant="bodySmall" data-testid="fork-preview-loading">
              {t('features.agentLifecycle.fork.loading', 'Reading what the fork carries.')}
            </Typography>
          )}
          {previewFailed && (
            <>
              <Typography role="alert" variant="bodySmall" data-testid="fork-preview-error">
                {t('features.agentLifecycle.fork.previewFailed', 'Could not read what the fork carries.')}
              </Typography>
              <BaseBtn variant="secondary" onClick={onRetryPreview} data-testid="fork-preview-retry">
                {t('features.agentLifecycle.fork.tryAgain', 'Try again')}
              </BaseBtn>
            </>
          )}
          {preview !== undefined && (
            <ForkPreviewSections entityType={entityType} preview={preview} dropped={dropped} onToggleSkill={toggleSkill} />
          )}
          {!chosen && (
            <Typography variant="bodySmall">
              {t('features.agentLifecycle.fork.chooseFirst', 'Choose the project the copy is created in.')}
            </Typography>
          )}
          {error !== undefined && (
            <Typography
              role="alert"
              variant="bodySmall"
              data-testid="fork-error"
            >
              {error}
            </Typography>
          )}
        </Box>
      }
    />
  );
}

/** A skill or a toolkit is the whole fork: it lists nothing, and says what its copy does not carry. */
function StandaloneNote({ entityType }: { readonly entityType: 'skill' | 'toolkit' }): ReactNode {
  if (entityType === 'toolkit') {
    return (
      <Typography variant="bodySmall" data-testid="fork-credentials-note">
        {t(
          'features.agentLifecycle.fork.credentials',
          'Credentials of toolkits are not copied. For each toolkit that needs authentication, enter the credentials again (API keys, user names, tokens, passwords).',
        )}
      </Typography>
    );
  }
  return (
    <Typography variant="bodySmall" data-testid="fork-skill-files-note">
      {t(
        'features.agentLifecycle.fork.skillFiles',
        'The copy holds the instructions, the tags, the front matter and the run settings of this version. Package files are not copied: export the skill and import it to move them.',
      )}
    </Typography>
  );
}

function ForkPreviewSections({
  entityType,
  preview,
  dropped,
  onToggleSkill,
}: {
  readonly entityType: ForkKind;
  readonly preview: ForkPreview;
  readonly dropped: ReadonlySet<string>;
  readonly onToggleSkill: (id: string) => void;
}): ReactNode {
  const selected = preview.skills.length - dropped.size;
  if (isStandaloneFork(entityType)) return <StandaloneNote entityType={entityType} />;
  return (
    <>
      {preview.notes.trim() !== '' && (
        <>
          <Typography variant="labelMedium">{t('features.agentLifecycle.fork.notes', 'EDITOR NOTES')}</Typography>
          <Typography
            variant="bodySmall"
            data-testid="fork-entity-notes"
            sx={notesSx}
          >
            {preview.notes}
          </Typography>
        </>
      )}
      {preview.nested.length > 0 && (
        <NameList
          testId="fork-nested"
          heading={t('features.agentLifecycle.fork.nested', 'NESTED AGENTS AND PIPELINES ({{count}})', { count: preview.nested.length })}
          names={preview.nested.map((entry) => entry.name)}
        />
      )}
      {preview.toolkits.length > 0 && (
        <>
          <NameList
            testId="fork-toolkits"
            heading={t('features.agentLifecycle.fork.toolkits', 'TOOLKITS ({{count}})', { count: preview.toolkits.length })}
            names={preview.toolkits.map((entry) => `${entry.name} (${entry.type})`)}
          />
          <Typography variant="bodySmall" data-testid="fork-credentials-note">
            {t(
              'features.agentLifecycle.fork.credentials',
              'Credentials of toolkits are not copied. For each toolkit that needs authentication, enter the credentials again (API keys, user names, tokens, passwords).',
            )}
          </Typography>
        </>
      )}
      {preview.skills.length > 0 && (
        <>
          <Typography variant="labelMedium">{t('features.agentLifecycle.fork.skills', 'SKILLS')}</Typography>
          <Typography variant="bodySmall" data-testid="fork-skills-count">
            {t('features.agentLifecycle.fork.skillCount', '{{selected}} of {{total}} skills selected', {
              selected,
              total: preview.skills.length,
            })}
          </Typography>
          <Box sx={listSx} data-testid="fork-skills">
            {preview.skills.map((skill) => (
              <FormControlLabel
                key={skill.id}
                label={skill.name}
                control={<BaseCheckbox size="small" checked={!dropped.has(skill.id)} onChange={() => onToggleSkill(skill.id)} />}
              />
            ))}
          </Box>
        </>
      )}
    </>
  );
}

function NameList({ heading, names, testId }: { readonly heading: string; readonly names: readonly string[]; readonly testId: string }): ReactNode {
  return (
    <>
      <Typography variant="labelMedium">{heading}</Typography>
      <Box component="ul" sx={plainListSx} data-testid={testId}>
        {names.map((name, index) => (
          <Typography key={`${name}-${String(index)}`} component="li" variant="bodySmall">
            {name}
          </Typography>
        ))}
      </Box>
    </>
  );
}

function ForkCompleteView({
  report,
  open,
  onDone,
  onClose,
}: {
  readonly report: ForkReport;
  readonly open: boolean;
  readonly onDone: () => void;
  readonly onClose: () => void;
}): ReactNode {
  const needsSetup = report.toolkitsNeedingSetup;
  // "Fork Complete" and "Got it" only when the copy of the main entity exists. Else
  // the title says it was not copied, and the button only closes.
  const mainCopied = report.copyId !== undefined;
  const title = mainCopied
    ? t('features.agentLifecycle.fork.completeTitle', 'Fork Complete')
    : t('features.agentLifecycle.fork.incompleteTitle', 'The main entity was not copied');
  return (
    <BaseModal
      open={open}
      title={title}
      data-testid="fork-complete-dialog"
      onClose={onClose}
      actions={{
        node: (
          <BaseBtn variant="contained" onClick={mainCopied ? onDone : onClose} data-testid="fork-complete-got-it">
            {mainCopied ? t('features.agentLifecycle.fork.gotIt', 'Got it') : t('features.agentLifecycle.fork.close', 'Close')}
          </BaseBtn>
        ),
      }}
      content={
        <Box sx={contentSx}>
          {report.entities.length > 0 && (
            <NameList
              testId="fork-complete-entities"
              heading={t('features.agentLifecycle.fork.createdEntities', 'AGENTS AND PIPELINES CREATED ({{count}})', { count: report.entities.length })}
              names={report.entities.map((entity) => `${entity.name} (${entity.kind})`)}
            />
          )}
          {report.skills.length > 0 && (
            <NameList
              testId="fork-complete-skills"
              heading={t('features.agentLifecycle.fork.createdSkills', 'SKILLS CREATED ({{count}})', { count: report.skills.length })}
              names={report.skills.map((skill) => skill.name)}
            />
          )}
          {report.toolkits.length > 0 && (
            <NameList
              testId="fork-complete-toolkits"
              heading={t('features.agentLifecycle.fork.createdToolkits', 'TOOLKITS CREATED ({{count}})', { count: report.toolkits.length })}
              names={report.toolkits.map((toolkit) => toolkit.name)}
            />
          )}
          {needsSetup > 0 && (
            <Typography variant="bodySmall" data-testid="fork-complete-setup">
              {t('features.agentLifecycle.fork.needsSetup', '{{count}} toolkits need their credentials entered again.', { count: needsSetup })}
            </Typography>
          )}
          {report.failures.length > 0 && (
            <>
              <Typography variant="labelMedium">
                {t('features.agentLifecycle.fork.failed', 'NOT COPIED ({{count}})', { count: report.failures.length })}
              </Typography>
              <Box component="ul" sx={plainListSx} data-testid="fork-complete-failures" role="alert">
                {report.failures.map((failure, index) => (
                  <Typography key={`${failure.name}-${String(index)}`} component="li" variant="bodySmall">
                    {failure.name === '' ? failure.message : `${failure.name}: ${failure.message}`}
                  </Typography>
                ))}
              </Box>
            </>
          )}
        </Box>
      }
    />
  );
}

const contentSx: SxProps<Theme> = { display: 'flex', flexDirection: 'column', gap: 1, minWidth: '22rem' };
const notesSx: SxProps<Theme> = { whiteSpace: 'pre-wrap', overflowWrap: 'anywhere', maxHeight: '10rem', overflowY: 'auto' };
const listSx: SxProps<Theme> = { display: 'flex', flexDirection: 'column', maxHeight: '12rem', overflowY: 'auto' };
const plainListSx: SxProps<Theme> = { m: 0, pl: 3, display: 'flex', flexDirection: 'column', maxHeight: '10rem', overflowY: 'auto' };
