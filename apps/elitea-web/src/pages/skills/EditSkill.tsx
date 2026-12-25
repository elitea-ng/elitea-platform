import type { ReactNode } from 'react';
import { useEffect, useMemo, useState } from 'react';

import Typography from '@mui/material/Typography';

import { useNavigate, useParams } from '@tanstack/react-router';

import {
  exportSkillPackage,
  isSkillValid,
  skillVersionKey,
  SkillCompareModal,
  NewSkillVersionModal,
  SkillPublishControls,
  SkillTrustPanel,
  useBindSkillIconMutation,
  useSkill,
  useSkillMutations,
  type SkillIconControl,
  type SkillIconMeta,
  type SkillRecord,
  type SkillVersion,
  type SkillWriteInput,
} from '@/features/skills';
import { EliteaApiError } from '@/shared/api/generated/mutator';
import { triggerBlobDownload } from '@/shared/lib/download';
import { usePermissionSet } from '@/widgets/sidebar';
import { t } from '@/shared/i18n';
import { BaseModal } from '@/shared/ui/BaseModal';
import { DeleteEntityModal } from '@/shared/ui/DeleteEntityModal';
import { NoticeToast } from '@/shared/ui/NoticeToast';
import { usePageCrumbs } from '@/shared/ui/page-chrome';
import { pageSx } from '@/widgets/page-header';
import Box from '@mui/material/Box';

import { EditSkillEditorTabs } from './EditSkillEditorTabs';
import { useEditSkillVersionControls } from './lib/useEditSkillVersionControls';
import { useImportNotice } from './lib/importedNotice';
import { useSelectedProjectId } from './lib/useSelectedProjectId';
import { SkillEditorHeader } from './SkillEditorHeader';
import { SkillTryButton } from './SkillTryButton';
import { parseObjectId } from '@elitea/client-core/ids';

interface EditSkillParams {
  readonly tab?: string;
  readonly skillId?: string;
  readonly version?: string;
}

function toSkillExtraFields(
  version: SkillVersion | undefined,
): Pick<SkillWriteInput, 'frontmatter_json' | 'run_settings'> {
  if (!version) return {};
  return {
    ...(version.frontmatter_json === undefined ? {} : { frontmatter_json: version.frontmatter_json }),
    ...(version.run_settings === undefined ? {} : { run_settings: version.run_settings }),
  };
}

export function toSkillForm(skill: SkillRecord | undefined): SkillWriteInput {
  if (!skill) return { name: '', description: '', instructions: '', tags: [] };
  const version = skill.version_details ?? skill.versions?.[0];
  return {
    name: skill.name,
    description: skill.description ?? '',
    instructions: version ? version.instructions : '',
    tags: version ? version.tags : [],
    ...toSkillExtraFields(version),
  };
}

export { skillVersionKey };

function nonEmptyString(value: unknown): string | undefined {
  return typeof value === 'string' && value !== '' ? value : undefined;
}

export function toSkillIconMeta(skill: SkillRecord | undefined): SkillIconMeta | null {
  const version = skill?.version_details ?? skill?.versions?.[0];
  const iconMeta = version?.meta?.['icon_meta'] as { name?: unknown; url?: unknown } | undefined;
  const name = nonEmptyString(iconMeta?.name);
  const url = nonEmptyString(iconMeta?.url);
  return name !== undefined && url !== undefined ? { name, url } : null;
}

export function skillIconVersionId(
  skill: SkillRecord | undefined,
  routeVersion: string | undefined,
): string | undefined {
  const fromRoute = parseObjectId(routeVersion);
  if (fromRoute !== null) return fromRoute;
  const id = skill?.version_details?.id ?? skill?.versions?.[0]?.id;
  return id === undefined ? undefined : String(id);
}

function buildSkillIconControl(args: {
  readonly projectId: string | undefined;
  readonly versionId: string | undefined;
  readonly iconMeta: SkillIconMeta | null;
  readonly bind: (versionId: string, iconMeta: SkillIconMeta | null) => void;
}): SkillIconControl | undefined {
  const { projectId, versionId } = args;
  if (!projectId || !versionId) return undefined;
  return {
    projectId,
    versionId,
    iconMeta: args.iconMeta,
    onIconChange: (iconMeta) => {
      args.bind(versionId, iconMeta);
    },
  };
}

function isConflict(error: unknown): boolean {
  return error instanceof EliteaApiError && error.failure.kind === 'http' && error.failure.status === 409;
}

export function EditSkill(): ReactNode {
  const navigate = useNavigate();
  const params = useParams({ strict: false }) as EditSkillParams;
  const projectId = useSelectedProjectId();
  const detail = useSkill(projectId, params.skillId, params.version);
  const mutations = useSkillMutations(projectId);
  const importNotice = useImportNotice();
  const initialValue = useMemo(() => toSkillForm(detail.data), [detail.data]);
  const [value, setValue] = useState<SkillWriteInput>(initialValue);
  const [showErrors, setShowErrors] = useState(false);
  const [deleteOpen, setDeleteOpen] = useState(false);
  const [versionOpen, setVersionOpen] = useState(false);
  const [versionError, setVersionError] = useState<string>();
  const [error, setError] = useState<string>();
  const [editorTab, setEditorTab] = useState<'instructions' | 'files'>('instructions');
  const permissions = usePermissionSet(projectId);
  const bindIcon = useBindSkillIconMutation(projectId ?? '');
  const versionControls = useEditSkillVersionControls({
    tab: params.tab,
    skillId: params.skillId,
    version: params.version,
    skill: detail.data,
    mutations,
    setError,
  });

  useEffect(() => setValue(initialValue), [initialValue]);

  const iconControl = buildSkillIconControl({
    projectId,
    versionId: skillIconVersionId(detail.data, params.version),
    iconMeta: toSkillIconMeta(detail.data),
    bind: (versionId, iconMeta) => {
      void bindIcon
        .mutateAsync({ versionId, iconMeta })
        .then(() => detail.refetch())
        .catch(() => setError(t('skills.edit.iconError', 'Failed to update the skill icon.')));
    },
  });

  const isDirty = JSON.stringify(value) !== JSON.stringify(initialValue);
  const { versions, goToVersion } = versionControls;

  const save = (): void => {
    setShowErrors(true);
    if (!isSkillValid(value) || !params.skillId) return;
    void mutations.update
      .mutateAsync({
        skillId: params.skillId,
        input: value,
        ...(params.version ? { versionId: params.version } : {}),
      })
      .catch(() => setError(t('skills.edit.saveError', 'Failed to save the skill.')));
  };

  const createVersion = (name: string): void => {
    if (!params.skillId) return;
    setVersionError(undefined);
    const sourceVersion = parseObjectId(params.version);
    void mutations.createVersion
      .mutateAsync({
        skillId: params.skillId,
        // The run settings and the spec fields are part of what a version holds,
        // so the new one starts from the form's, not from the defaults (#4372).
        input: {
          name,
          // A version holds the package files too, so it starts from the one on screen (#4389).
          ...(sourceVersion === null ? {} : { source_version_id: sourceVersion }),
          instructions: value.instructions,
          tags: value.tags,
          ...(value.frontmatter_json === undefined ? {} : { frontmatter_json: value.frontmatter_json }),
          ...(value.run_settings === undefined ? {} : { run_settings: value.run_settings }),
        },
      })
      .then((created) => {
        setVersionOpen(false);
        const createdId = created.version_details?.id;
        if (createdId !== undefined) goToVersion(String(createdId));
      })
      .catch((caught: unknown) => {
        setVersionError(
          isConflict(caught)
            ? t('skills.edit.versionNameExists', 'Version name already exists. Please choose a different name.')
            : t('skills.edit.createVersionError', 'Failed to create the version.'),
        );
      });
  };

  const doExport = async (): Promise<void> => {
    if (!projectId || !params.skillId) return;
    try {
      const exported = await exportSkillPackage(projectId, params.skillId, params.version, detail.data?.name || 'skill');
      triggerBlobDownload(exported.blob, exported.filename);
    } catch {
      setError(t('skills.edit.exportError', 'Failed to export the skill.'));
    }
  };

  usePageCrumbs([{ label: detail.data?.name || t('skills.edit.title', 'Skill') }]);

  if (detail.isFetching && detail.data === undefined) {
    return <Typography>{t('skills.edit.loading', 'Loading skill…')}</Typography>;
  }
  if (detail.isError || !detail.data) {
    return <Typography role="alert">{t('skills.edit.loadError', 'Failed to load this skill.')}</Typography>;
  }

  return (
    <Box sx={pageSx}>
      <SkillEditorHeader
        skill={detail.data}
        versions={versions}
        activeVersion={params.version}
        isDirty={isDirty}
        isSaving={mutations.update.isPending}
        isSettingDefault={mutations.setDefault.isPending}
        onNavigateVersion={goToVersion}
        onNewVersion={() => setVersionOpen(true)}
        onSetDefault={(version) => {
          if (params.skillId) {
            void mutations.setDefault.mutateAsync({ skillId: params.skillId, versionId: version });
          }
        }}
        onCompare={versionControls.compare.onOpen}
        onRestore={versionControls.restore.onOpen}
        onDeleteVersion={versionControls.deleteVersion.onOpen}
        onSave={save}
        onDiscard={() => setValue(initialValue)}
        onDelete={() => setDeleteOpen(true)}
        onExport={() => void doExport()}
        publishing={
          <>
            <SkillTryButton skillId={params.skillId} name={detail.data.name} isDirty={isDirty} />
            <SkillPublishControls
              projectId={projectId}
              skill={detail.data}
              skillId={params.skillId}
              versionId={params.version}
              permissions={permissions}
              onPublished={() => void detail.refetch()}
            />
          </>
        }
      />
      <SkillTrustPanel
        projectId={projectId}
        skillId={params.skillId}
        canEdit={permissions.has('models.applications.skills.update')}
        revisionHint={detail.dataUpdatedAt.toString()}
      />
      {error && <Typography role="alert">{error}</Typography>}
      <EditSkillEditorTabs
        editorTab={editorTab}
        onTabChange={setEditorTab}
        projectId={projectId ?? ''}
        skillId={params.skillId ?? ''}
        skill={detail.data}
        versionId={skillIconVersionId(detail.data, params.version)}
        value={value}
        onChange={setValue}
        saving={mutations.update.isPending}
        showErrors={showErrors}
        iconControl={iconControl}
        canUpdateFiles={permissions.has('models.applications.skills.update')}
      />
      <DeleteEntityModal
        open={deleteOpen}
        name={detail.data.name}
        confirming={mutations.remove.isPending}
        onClose={() => setDeleteOpen(false)}
        onConfirm={() => {
          if (!params.skillId) return;
          void mutations.remove.mutateAsync({ skillId: params.skillId }).then(() =>
            navigate({ to: '/skills/$tab', params: { tab: params.tab ?? 'all' }, replace: true }),
          );
        }}
      />
      <NewSkillVersionModal
        open={versionOpen}
        existingNames={versions.map((version) => version.name)}
        confirming={mutations.createVersion.isPending}
        error={versionError}
        onClose={() => setVersionOpen(false)}
        onConfirm={createVersion}
      />
      {versionControls.compare.open && (
        <SkillCompareModal
          open={versionControls.compare.open}
          onClose={versionControls.compare.onClose}
          versions={versions}
          leftVersionKey={versionControls.activeVersionKey}
        />
      )}
      <BaseModal
        open={versionControls.restore.open}
        variant="simple"
        title={t('skills.edit.restoreVersionTitle', 'Restore this version?')}
        onClose={versionControls.restore.onClose}
        onConfirm={versionControls.restore.onConfirm}
        actions={{ confirming: versionControls.restore.confirming }}
        content={
          <Typography>
            {t(
              'skills.edit.restoreVersionBody',
              'This copies the current version’s instructions and tags onto base, overwriting base’s current content. This cannot be undone.',
            )}
          </Typography>
        }
      />
      <DeleteEntityModal
        open={versionControls.deleteVersion.open}
        name={versionControls.deleteVersion.name}
        confirming={versionControls.deleteVersion.confirming}
        onClose={versionControls.deleteVersion.onClose}
        onConfirm={versionControls.deleteVersion.onConfirm}
      />
      <NoticeToast message={importNotice.message} onClose={importNotice.onClose} testId="skill-import-notice" />
    </Box>
  );
}
