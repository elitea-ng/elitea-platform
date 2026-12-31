import type { ReactNode } from 'react';

import { useNavigate } from '@tanstack/react-router';

import Box from '@mui/material/Box';
import Tooltip from '@mui/material/Tooltip';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import { t } from '@/shared/i18n';
import { AuxiliaryTextButton } from '@/shared/ui/ShowMoreButton';

const HTTP_NOT_FOUND = 404;
const HTTP_FORBIDDEN = 403;

/** Duck-typed against `EliteaApiError`: the HTTP status of a failed query, or undefined. */
function failureStatus(error: unknown): number | undefined {
  if (typeof error !== 'object' || error === null || !('failure' in error)) return undefined;
  const status = (error as { readonly failure?: { readonly status?: unknown } }).failure?.status;
  return typeof status === 'number' ? status : undefined;
}

/** The Marketplace listing a fork was made from. */
export interface ForkListing {
  readonly id: string;
  readonly name: string;
}

export interface ForkedFromRowProps {
  readonly originalApplicationName: string | undefined;
  /** The query's raw `EliteaApiError`, so the row can tell a 403 or a 404 apart from "still loading". */
  readonly error: unknown;
  /** The listing of a fork from the Marketplace: the row opens its page. */
  readonly listing: ForkListing | undefined;
  readonly isCatalogSource: boolean;
}

/** The tooltip of a row without a link: why there is none, or the plain hint when there is nothing to say. */
function unavailableReason(status: number | undefined, isCatalogSource: boolean): string | undefined {
  if (status === HTTP_FORBIDDEN) return t('agents.applicationInformation.forkedFromForbiddenTooltip', 'You do not have permission to see the original agent');
  if (status === HTTP_NOT_FOUND) return t('agents.applicationInformation.forkedFromDeletedTooltip', 'The original agent was deleted');
  if (isCatalogSource) return t('agents.applicationInformation.forkedFromCatalogTooltip', 'The original is in the Marketplace, and its listing is not known');
  return undefined;
}

/**
 * The "Forked from" row of the Information panel (#4972).
 *
 * A source from the Marketplace opens its Marketplace listing. Any other source is plain text: this panel does not know
 * how to switch the project, so it links nowhere. The reason is in a tooltip when the original is not visible: no
 * permission (403), or deleted (404). The list rows open the original.
 */
export function ForkedFromRow({ originalApplicationName, error, listing, isCatalogSource }: ForkedFromRowProps): ReactNode {
  const navigate = useNavigate();
  const label = t('agents.applicationInformation.forkedFromLabel', 'Forked from:');
  if (isCatalogSource && listing !== undefined) {
    return (
      <Box sx={rowSx}>
        <Typography variant="bodyMedium">{label}</Typography>
        <AuxiliaryTextButton
          onClick={() => void navigate({ to: '/marketplace/$kind/$listingId', params: { kind: 'agents', listingId: listing.id } })}
          data-testid="application-information-forked-listing"
        >
          {listing.name === '' ? t('agents.applicationInformation.marketplaceListing', 'Marketplace listing') : listing.name}
        </AuxiliaryTextButton>
      </Box>
    );
  }
  const status = failureStatus(error);
  const isOff = status === HTTP_FORBIDDEN || status === HTTP_NOT_FOUND;
  const reason = unavailableReason(status, isCatalogSource);
  const fallbackName = listing?.name === undefined || listing.name === '' ? t('agents.applicationInformation.originalAgentFallback', 'Original agent') : listing.name;
  return (
    <Box sx={rowSx}>
      <Typography variant="bodyMedium">{label}</Typography>
      {/* A tooltip only where it says something: this row has no link to the original, so it never says "Go to". */}
      <Tooltip title={reason ?? ''}>
        <Typography
          variant="bodyMedium"
          sx={isOff ? disabledSx : undefined}
          aria-disabled={isOff}
        >
          {originalApplicationName ?? fallbackName}
        </Typography>
      </Tooltip>
    </Box>
  );
}

const rowSx: SxProps<Theme> = {
  display: 'flex',
  flexDirection: 'row',
  alignItems: 'center',
  gap: 1.5,
};

const disabledSx: SxProps<Theme> = { color: 'text.disabled', cursor: 'not-allowed' };
