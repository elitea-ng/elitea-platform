/**
 * The bodies of the two server rows (issue 3994 L3/L4).
 *
 * A server section reads like a local content hit — where it sits, then its
 * text — with a cloud icon and the words "Search index", so a reader can tell
 * a hit the server ranked (by meaning as well as words) from one the browser
 * matched. A symbol reads `Router · class` over `internal/api/router.go · L12–40`.
 */
import CloudOutlinedIcon from '@mui/icons-material/CloudOutlined';
import CodeIcon from '@mui/icons-material/Code';
import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';

import type { ServerSectionHit, WikiSymbolHit } from '../lib/remoteHits';

const tagSx = { color: 'role.textMuted', flexShrink: 0, marginInlineStart: 'auto' } as const;

export function ServerRowBody({ hit, pageTitle }: { readonly hit: ServerSectionHit; readonly pageTitle: string }): React.JSX.Element {
  // The engine's place starts with the page's own title; the tree's title replaces it.
  const heading = hit.place.split(' › ').slice(1);
  return (
    <>
      <CloudOutlinedIcon fontSize="small" aria-hidden />
      <Box sx={{ minWidth: 0, flex: 1 }}>
        <Typography variant="labelMedium" noWrap data-testid="wiki-search-path">
          {[pageTitle, ...heading].join(' › ')}
        </Typography>
        {hit.snippet === '' ? null : (
          <Typography variant="bodySmall" sx={{ color: 'role.textMuted' }} noWrap>
            {hit.snippet}
          </Typography>
        )}
      </Box>
      <Typography variant="labelSmall" sx={tagSx} data-testid="wiki-search-server-tag">
        {t('deepwiki.search.serverTag', 'Search index')}
      </Typography>
    </>
  );
}

function lines(hit: WikiSymbolHit): string {
  if (hit.startLine === undefined) return '';
  return hit.endLine === undefined || hit.endLine === hit.startLine
    ? ` · L${String(hit.startLine)}`
    : ` · L${String(hit.startLine)}–${String(hit.endLine)}`;
}

export function SymbolRowBody({ hit }: { readonly hit: WikiSymbolHit }): React.JSX.Element {
  return (
    <>
      <CodeIcon fontSize="small" aria-hidden />
      <Box sx={{ minWidth: 0 }}>
        <Typography variant="bodyMedium" noWrap>
          {hit.kind === '' ? hit.name : `${hit.name} · ${hit.kind}`}
        </Typography>
        <Typography variant="bodySmall" sx={{ color: 'role.textMuted' }} noWrap data-testid="wiki-search-symbol-path">
          {`${hit.path}${lines(hit)}`}
        </Typography>
      </Box>
    </>
  );
}
