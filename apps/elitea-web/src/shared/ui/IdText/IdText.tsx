import type { ReactNode } from 'react';

import ContentCopyIcon from '@mui/icons-material/ContentCopy';
import Box from '@mui/material/Box';
import IconButton from '@mui/material/IconButton';
import Tooltip from '@mui/material/Tooltip';
import Typography from '@mui/material/Typography';

import { monoFontFamily } from '@/shared/brand/typeScale';
import { t } from '@/shared/i18n';
import { handleCopy } from '@/shared/lib/clipboard';

/** How many characters a shortened id keeps before its ellipsis. */
export const SHORT_ID_LENGTH = 8;

/** @public */
export interface IdTextProps {
  /** The full id (a GUID). It is always the accessible name and the tooltip. */
  id: string;
  /** The person-readable name, when the page has it: shown instead of the id, the id stays in the tooltip. */
  name?: string | undefined;
  /** Show only the first 8 characters and an ellipsis (no name source, or a list too tight for a whole GUID). */
  short?: boolean;
  /** Adds a copy button; only where the space allows. */
  copy?: boolean;
  onCopied?: () => void;
  'data-testid'?: string;
}

/** The first 8 characters of an id and an ellipsis; a shorter id is returned whole. */
export function shortId(id: string): string {
  return id.length > SHORT_ID_LENGTH ? `${id.slice(0, SHORT_ID_LENGTH)}…` : id;
}

const GUIDS_IN_TEXT = /[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}/g;

/** A text with every id in it shortened: for a label that is a plain string. */
export function shortenIds(text: string): string {
  return text.replace(GUIDS_IN_TEXT, shortId);
}

/** A sentence that names objects by id: the ids are shortened, the whole sentence is the tooltip. */
export function ShortIds({ text }: { readonly text: string }): ReactNode {
  const short = shortenIds(text);
  return short === text ? text : <span title={text}>{short}</span>;
}

/**
 * An object id in the interface: one line, ellipsis at the end (never a cut
 * character), the full id as the accessible name and the tooltip. With a
 * `name` the name is shown and the id stays reachable in the tooltip.
 */
export function IdText({
  id,
  name,
  short = false,
  copy = false,
  onCopied,
  'data-testid': dataTestId,
}: IdTextProps): ReactNode {
  const named = name !== undefined && name !== '';
  const title = named ? `${name} (${id})` : id;
  const text = named ? name : short ? shortId(id) : id;
  return (
    <Box sx={{ display: 'inline-flex', alignItems: 'center', gap: 0.5, minWidth: 0, maxWidth: '100%' }}>
      <Tooltip title={title} placement="top" arrow>
        <Typography
          component="span"
          variant="inherit"
          data-testid={dataTestId}
          data-id={id}
          sx={{
            minWidth: 0,
            overflow: 'hidden',
            textOverflow: 'ellipsis',
            whiteSpace: 'nowrap',
            ...(named ? {} : { fontFamily: monoFontFamily }),
          }}
        >
          {text}
        </Typography>
      </Tooltip>
      {copy ? (
        <Tooltip title={t('shared.ui.idText.copy', 'Copy ID')} placement="top">
          <IconButton
            size="small"
            aria-label={t('shared.ui.idText.copyAria', 'Copy ID {{id}}', { id })}
            onClick={() => void handleCopy(id).then(() => onCopied?.())}
            sx={{ flex: 'none' }}
          >
            <ContentCopyIcon fontSize="inherit" />
          </IconButton>
        </Tooltip>
      ) : null}
    </Box>
  );
}
