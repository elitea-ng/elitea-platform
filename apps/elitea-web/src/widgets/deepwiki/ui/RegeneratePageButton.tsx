/**
 * "Regenerate this page" (issue 3994 L7): writes the open page of the newest
 * version again, with its progress in the generation card. An icon beside the
 * edit action on any page (a reader may judge it stale); a labelled button on
 * a page that failed to generate. Nothing when the reader may not regenerate
 * (an older version, a run already going, no toolkit); disabled with the
 * reason when the wiki cannot (no stored plan, an artifact folder).
 */
import AutorenewIcon from '@mui/icons-material/Autorenew';
import IconButton from '@mui/material/IconButton';
import Tooltip from '@mui/material/Tooltip';

import { t } from '@/shared/i18n';
import { BaseBtn } from '@/shared/ui/BaseBtn';

import { useReaderActions } from '../model/readerActions';

export function RegeneratePageButton({
  pageKey,
  failed = false,
}: {
  /** The page's object key in the open version. */
  readonly pageKey: string;
  /** On a failed page: a labelled button. */
  readonly failed?: boolean;
}): React.JSX.Element | null {
  const { regenerate, regenerateUnavailable } = useReaderActions();
  if (regenerate === undefined && regenerateUnavailable === undefined) return null;
  const label = t('deepwiki.regenerate.action', 'Regenerate this page');
  const disabled = regenerate === undefined;
  const onClick = () => {
    regenerate?.(pageKey);
  };
  const control = failed ? (
    <BaseBtn
      variant="secondary"
      size="small"
      startIcon={<AutorenewIcon fontSize="small" />}
      onClick={onClick}
      disabled={disabled}
      data-testid="wiki-page-regenerate"
    >
      {label}
    </BaseBtn>
  ) : (
    <IconButton color="tertiary" aria-label={label} onClick={onClick} disabled={disabled} data-testid="wiki-page-regenerate">
      <AutorenewIcon fontSize="small" />
    </IconButton>
  );
  // A disabled control fires no events: the tooltip listens on its wrapper.
  return (
    <Tooltip title={regenerateUnavailable ?? label}>
      <span data-testid={disabled ? 'wiki-page-regenerate-unavailable' : undefined}>{control}</span>
    </Tooltip>
  );
}
