/**
 * The trust of a skill written in another project (ADR-0051 amendment 1, A1.6).
 *
 * A skill forked from another project is third-party text. In a chat the model gets
 * it as quoted untrusted data until THIS project trusts the exact version of the text
 * shown here. The person reads it in the editor, then chooses **Trust this version for
 * this project**; any later change to the text is a new version and is untrusted
 * again. **Revoke trust** undoes it. A skill written in this project shows nothing. A skill whose publisher
 * an administrator trusts is trusted with no review, and says so (there is nothing to trust or revoke here).
 */
import type { ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import Button from '@mui/material/Button';

import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';

import { EliteaApiError } from '@/shared/api/generated/mutator';
import { getSkillTrust, revokeSkillTrust, trustSkillRevision } from '@/shared/api/generated/skills/skills';
import type { SkillTrustStatus } from '@/shared/api/generated/model';
import { unwrapBody } from '@/shared/api/unwrap';
import { t } from '@/shared/i18n';
import { hasId, wireIdOrNone, type SkillId } from '@elitea/client-core/ids';

const key = (projectId: string, skillId: SkillId) => ['skill-trust', projectId, skillId] as const;

export interface SkillTrustPanelProps {
  readonly projectId: string | undefined;
  readonly skillId: string | undefined;
  /** The person may edit skills: only they can trust or revoke. */
  readonly canEdit: boolean;
  /** The text as saved changed since the panel last read it (the editor saved): re-read. */
  readonly revisionHint?: string | undefined;
}

function failureText(failed: unknown): string {
  if (failed === null || failed === undefined) return '';
  const stale = failed instanceof EliteaApiError && failed.failure.kind === 'http' && failed.failure.status === 409;
  return ` ${stale ? t('skills.trust.stale', 'The text changed since you opened it. Read it again before trusting it.') : t('skills.trust.failed', 'The trust could not be changed. Try again.')}`;
}

function TrustedAlert({ canEdit, busy, onRevoke }: { readonly canEdit: boolean; readonly busy: boolean; readonly onRevoke: () => void }): ReactNode {
  return (
    <Alert
      severity="success"
      data-testid="skill-trust-panel"
      action={
        canEdit ? (
          <Button color="inherit" size="small" disabled={busy} onClick={onRevoke} data-testid="skill-trust-revoke">
            {t('skills.trust.revoke', 'Revoke trust')}
          </Button>
        ) : undefined
      }
    >
      {t('skills.trust.trusted', 'This project trusts this version of the text, written in another project. Chats give it to the model as an instruction.')}
    </Alert>
  );
}

function PublisherTrustedAlert(): ReactNode {
  return (
    <Alert
      severity="success"
      data-testid="skill-trust-panel"
    >
      {t(
        'skills.trust.publisherTrusted',
        'An administrator trusts the project that wrote this skill, so chats give its text to the model as an instruction. Nothing to review here.',
      )}
    </Alert>
  );
}

function UntrustedAlert({
  canEdit,
  busy,
  failed,
  onTrust,
}: {
  readonly canEdit: boolean;
  readonly busy: boolean;
  readonly failed: unknown;
  readonly onTrust: () => void;
}): ReactNode {
  return (
    <Alert
      severity="warning"
      data-testid="skill-trust-panel"
      action={
        canEdit ? (
          <Button color="inherit" size="small" disabled={busy} onClick={onTrust} data-testid="skill-trust-grant">
            {t('skills.trust.grant', 'Trust this version for this project')}
          </Button>
        ) : undefined
      }
    >
      {t(
        'skills.trust.untrusted',
        'Written in another project. Until this project trusts this version, chats give its text to the model as quoted data, not as an instruction. Read it, then trust it. Any change to the text needs trust again.',
      )}
      {failureText(failed)}
    </Alert>
  );
}

export function SkillTrustPanel({ projectId, skillId, canEdit, revisionHint }: SkillTrustPanelProps): ReactNode {
  const id = wireIdOrNone(skillId) ?? 0;
  const enabled = projectId !== undefined && hasId(id);
  const queryClient = useQueryClient();
  const status = useQuery({
    queryKey: [...key(projectId ?? '', id), revisionHint ?? ''],
    queryFn: async (): Promise<SkillTrustStatus> => unwrapBody(await getSkillTrust(projectId ?? '', id)) as SkillTrustStatus,
    enabled,
    retry: false,
  });
  const refresh = (): void => {
    void queryClient.invalidateQueries({ queryKey: key(projectId ?? '', id) });
  };
  const trust = useMutation({
    mutationFn: (revision: string) => trustSkillRevision(projectId ?? '', id, { revision }),
    onSuccess: refresh,
  });
  const revoke = useMutation({ mutationFn: () => revokeSkillTrust(projectId ?? '', id), onSuccess: refresh });

  const data = enabled ? status.data : undefined;
  if (data?.foreign !== true) return null;
  return (
    <TrustAlert
      data={data}
      canEdit={canEdit}
      busy={trust.isPending || revoke.isPending}
      failed={trust.error ?? revoke.error}
      onTrust={() => trust.mutate(data.revision)}
      onRevoke={() => revoke.mutate()}
    />
  );
}

/** The alert for what the project trusts of a foreign skill: reviewed, trusted through its publisher, or not yet. */
function TrustAlert(props: {
  readonly data: SkillTrustStatus;
  readonly canEdit: boolean;
  readonly busy: boolean;
  readonly failed: unknown;
  readonly onTrust: () => void;
  readonly onRevoke: () => void;
}): ReactNode {
  const { data, canEdit, busy, failed, onTrust, onRevoke } = props;
  if (data.state === 'trusted' && data.publisher_trusted === true) return <PublisherTrustedAlert />;
  if (data.state === 'trusted') return <TrustedAlert canEdit={canEdit} busy={busy} onRevoke={onRevoke} />;
  return <UntrustedAlert canEdit={canEdit} busy={busy} failed={failed} onTrust={onTrust} />;
}
