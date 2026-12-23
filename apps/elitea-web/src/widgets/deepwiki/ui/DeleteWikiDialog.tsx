/**
 * Delete a wiki and every object under it (DWIKI-011).
 *
 * ONE batchDelete over every key that starts with `{wiki_id}/`, manifest
 * included. The legacy screen deleted one artifact at a time and counted
 * successes into a sentence, so a partial failure left a half-deleted wiki that
 * still listed. Here the keys the server could not delete are shown BY NAME —
 * a partial result is a fact the operator has to act on, not a success count.
 *
 * Versions share the `wiki_id`, so this deletes EVERY version; the dialog
 * says so, since it opens beside a version picker.
 *
 * CONTROLLED (issue 3984): the trigger is the header's ⋮ menu, so this
 * renders the confirmation and the outcome, not a button of its own.
 */
import { useState } from 'react';

import Alert from '@mui/material/Alert';
import Stack from '@mui/material/Stack';
import Typography from '@mui/material/Typography';

import { listWikiObjects, type WikiManifest } from '@/entities/wiki';
import { useDeleteWiki, type DeleteWikiResult } from '@/features/wiki-settings';
import { t } from '@/shared/i18n';
import { DeleteEntityModal } from '@/shared/ui/DeleteEntityModal';
import type { ProjectId } from '@elitea/client-core/ids';

interface DeleteWikiDialogProps {
  readonly projectId: ProjectId;
  readonly wiki: WikiManifest;
  readonly open: boolean;
  readonly onClose: () => void;
  readonly onDeleted?: () => void;
}

export function DeleteWikiDialog({ projectId, wiki, open, onClose, onDeleted }: DeleteWikiDialogProps): React.JSX.Element {
  const [result, setResult] = useState<DeleteWikiResult | null>(null);
  const [failure, setFailure] = useState<string | null>(null);
  const remove = useDeleteWiki();
  const wikiId = wiki.wiki_id ?? '';

  const confirm = async (): Promise<void> => {
    // A manifest with no id names no prefix: `startsWith('/')` would match
    // nothing, and an empty prefix would match the whole bucket.
    if (wikiId === '') return;
    setFailure(null);
    try {
      // The key set is READ AT DELETE TIME, not taken from the manifest: a
      // manifest lists pages, and a wiki also holds analysis files, older
      // manifests and a repository context that the manifest does not name.
      const objects = await listWikiObjects(projectId);
      const keys = objects.map((o) => o.key).filter((key) => key.startsWith(`${wikiId}/`));
      const outcome = await remove.mutateAsync({ projectId, keys });
      setResult(outcome);
      onClose();
      if (outcome.failed.length === 0) onDeleted?.();
    } catch (cause) {
      setFailure(cause instanceof Error ? cause.message : String(cause));
      onClose();
    }
  };

  return (
    <Stack sx={{ gap: 1 }}>
      {failure === null ? null : (
        <Alert severity="error" data-testid="wiki-delete-error">{failure}</Alert>
      )}
      {result !== null && result.failed.length > 0 ? (
        <Alert severity="warning" data-testid="wiki-delete-partial">
          <Typography variant="bodySmall">
            {t('deepwiki.delete.partial', '{{deleted}} object(s) deleted; these remain:', { deleted: String(result.deleted) })}
          </Typography>
          <Stack component="ul" sx={{ gap: 0.25, m: 0, pl: 2 }}>
            {result.failed.map((key) => (
              <Typography key={key} component="li" variant="bodySmall">
                {key}
              </Typography>
            ))}
          </Stack>
        </Alert>
      ) : null}
      <DeleteEntityModal
        open={open}
        onClose={onClose}
        onConfirm={() => void confirm()}
        name={wiki.wiki_title ?? wikiId}
        confirming={remove.isPending}
        content={{
          extra: (
            <Typography variant="bodySmall" sx={{ color: 'role.textMuted' }} data-testid="wiki-delete-all-versions">
              {t(
                'deepwiki.delete.allVersions',
                'This deletes every version of this wiki and all its pages, not only the version that is open.',
              )}
            </Typography>
          ),
        }}
      />
    </Stack>
  );
}
