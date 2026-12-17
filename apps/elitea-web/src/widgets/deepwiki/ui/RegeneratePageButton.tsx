/**
 * "Regenerate this page" (issue 3994 L7): writes the open page of the newest
 * version again, with its progress in the generation card. An icon beside the
 * edit action on any page (a reader may judge it stale); a labelled button on
 * a page that failed to generate. Nothing when the reader may not regenerate
 * (an older version, a run already going, no toolkit).
 */
import AutorenewIcon from '@mui/icons-material/Autorenew';
import IconButton from '@mui/material/IconButton';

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
  const { regenerate } = useReaderActions();
  if (regenerate === undefined) return null;
  const label = t('deepwiki.regenerate.action', 'Regenerate this page');
  const onClick = () => {
    regenerate(pageKey);
  };
  if (failed) {
    return (
      <BaseBtn
        variant="secondary"
        size="small"
        startIcon={<AutorenewIcon fontSize="small" />}
        onClick={onClick}
        data-testid="wiki-page-regenerate"
      >
        {label}
      </BaseBtn>
    );
  }
  return (
    <IconButton color="tertiary" aria-label={label} title={label} onClick={onClick} data-testid="wiki-page-regenerate">
      <AutorenewIcon fontSize="small" />
    </IconButton>
  );
}
