/**
 * The Auto-discovery switch of one agent or pipeline version, or of one toolkit
 * (ADR-0080): whether the chat's Orchestrator may find the item. It reads the
 * stored value from the item's own detail and writes it through its own route,
 * never through the item's save form; the form's Save does not carry it.
 *
 * An item that is off still works when attached by hand. A published version is
 * read-only. A line says when the server reports the description too short to be
 * listed inline (`discovery_weak_description`; the field is optional, so the
 * line stays hidden until the server sends it).
 */
import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import FormControlLabel from '@mui/material/FormControlLabel';
import Typography from '@mui/material/Typography';
import { useMutation, useQueryClient } from '@tanstack/react-query';
import { memo, useCallback, useEffect, useState } from 'react';

import {
  getGetApplicationVersionDetailQueryKey,
  setToolkitDiscovery,
  setVersionDiscovery,
} from '@/shared/api/generated/applications/applications';
import type { ItemDiscovery } from '@/shared/api/generated/model';
import { EliteaApiError } from '@/shared/api/generated/mutator';
import { getGetToolkitQueryKey } from '@/shared/api/generated/toolkits/toolkits';
import { i18n, t } from '@/shared/i18n';
import { BaseSwitch } from '@/shared/ui/BaseSwitch';
import { InfoLabelWithTooltip } from '@/shared/ui/InfoLabelWithTooltip';

import catalogue from '../i18n/en.itemDiscoverySwitch.json';

// These strings ride with the chunk of the page that renders the switch, not
// the initial catalogue (bundle budget; scripts/i18n-backfill.mjs,
// ROUTE_CATALOGUES). Deep merge, no overwrite.
i18n.addResourceBundle('en', 'translation', catalogue, true, false);

export type ItemDiscoveryTarget =
  | { readonly kind: 'version'; readonly projectId: string; readonly applicationId: string; readonly versionId: string }
  | { readonly kind: 'toolkit'; readonly projectId: string; readonly toolkitId: string };

export interface ItemDiscoverySwitchProps {
  readonly target: ItemDiscoveryTarget;
  /** The stored value: `discovery_off` of the version or toolkit detail. */
  readonly off: boolean;
  /** The server's word that the description is too short to be listed inline; absent until the server sends it. */
  readonly weakDescription?: boolean | undefined;
  /** The person may not edit the page. */
  readonly disabled?: boolean | undefined;
  /** A published version is read-only, and says why. */
  readonly published?: boolean | undefined;
  /** Called with the stored value after a write, so the page can show it. */
  readonly onChanged?: ((off: boolean) => void) | undefined;
}

function describeError(error: unknown): string {
  const status = error instanceof EliteaApiError && 'status' in error.failure ? error.failure.status : 0;
  switch (status) {
    case 400:
      return t('features.itemDiscoverySwitch.readOnly', 'A published version cannot be changed. Unpublish it first.');
    case 403:
      return t('features.itemDiscoverySwitch.error.forbidden', 'You do not have permission to change this setting.');
    case 404:
      return t('features.itemDiscoverySwitch.error.notFound', 'This item no longer exists.');
    default:
      return t('features.itemDiscoverySwitch.error.generic', 'Could not save the Auto-discovery setting.');
  }
}

function detailQueryKey(target: ItemDiscoveryTarget): readonly unknown[] {
  return target.kind === 'version'
    ? getGetApplicationVersionDetailQueryKey(target.projectId, target.applicationId, target.versionId)
    : getGetToolkitQueryKey(target.projectId, target.toolkitId);
}

function write(target: ItemDiscoveryTarget, discoveryOff: boolean) {
  const body = { discovery_off: discoveryOff };
  return target.kind === 'version'
    ? setVersionDiscovery(target.projectId, target.applicationId, target.versionId, body)
    : setToolkitDiscovery(target.projectId, target.toolkitId, body);
}

export const ItemDiscoverySwitch = memo(function ItemDiscoverySwitch({
  target,
  off,
  weakDescription,
  disabled = false,
  published = false,
  onChanged,
}: ItemDiscoverySwitchProps) {
  const queryClient = useQueryClient();
  // What the server stored last: the prop, until a write answers.
  const [stored, setStored] = useState(off);
  useEffect(() => setStored(off), [off]);
  const mutation = useMutation({
    mutationFn: (discoveryOff: boolean) => write(target, discoveryOff),
    onSuccess: (response) => {
      const value = (response.data as ItemDiscovery).discovery_off;
      setStored(value);
      onChanged?.(value);
      // The item's detail carries the field: read it again.
      void queryClient.invalidateQueries({ queryKey: detailQueryKey(target) });
    },
  });
  const { mutate } = mutation;
  const onChange = useCallback((event: React.ChangeEvent<HTMLInputElement>) => mutate(!event.target.checked), [mutate]);

  const description =
    target.kind === 'version'
      ? t(
          'features.itemDiscoverySwitch.description.version',
          'When on, the Orchestrator in a chat can find this version and start it. When off, no chat finds it, but it still works when you attach it by hand.',
        )
      : t(
          'features.itemDiscoverySwitch.description.toolkit',
          'When on, the Orchestrator in a chat can find this toolkit and use its tools. When off, no chat finds it, but it still works when you attach it by hand.',
        );
  const label = t('features.itemDiscoverySwitch.label', 'Auto-discovery');

  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', gap: 0.5, marginTop: 2 }} data-testid={`item-discovery-${target.kind}`}>
      <FormControlLabel
        control={
          <BaseSwitch
            checked={!stored}
            onChange={onChange}
            disabled={disabled || published || mutation.isPending}
            aria-label={label}
            data-testid="item-discovery-switch"
          />
        }
        label={<InfoLabelWithTooltip label={label} tooltip={description} />}
      />
      {published ? (
        <Typography variant="bodySmall" sx={{ color: 'role.textMuted' }} data-testid="item-discovery-published">
          {t('features.itemDiscoverySwitch.readOnly', 'A published version cannot be changed. Unpublish it first.')}
        </Typography>
      ) : null}
      {weakDescription === true ? (
        <Typography variant="bodySmall" sx={{ color: 'role.textMuted' }} data-testid="item-discovery-weak-description">
          {t('features.itemDiscoverySwitch.weakDescription', 'Listed only by search: the description is too short.')}
        </Typography>
      ) : null}
      {mutation.error ? <Alert severity="error">{describeError(mutation.error)}</Alert> : null}
    </Box>
  );
});
