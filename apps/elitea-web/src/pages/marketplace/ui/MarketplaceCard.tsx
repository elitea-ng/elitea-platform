/**
 * One listing in the Marketplace grid (ADR-0051 decision 8): avatar, name,
 * one-line description, the like count and the current version.
 *
 * The whole card is ONE link to the listing page — a real `<a>`, so it opens
 * in a new tab, copies as an address and is reached by the keyboard with the
 * focus ring on the card. The name is the link's text, which is what a
 * screen reader announces; the like count is read as text, not as an icon.
 * It also shows the publisher, the heart (a button beside the link, for agents
 * and skills alike), the rating as text ("No ratings yet" until
 * reviews exist), the hire count, the tier, what the agent requires and a
 * "Hired v2.3" badge when this project hired it.
 */
import { memo } from 'react';

import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import Chip from '@mui/material/Chip';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import { Link, type RegisteredRouter } from '@tanstack/react-router';

import { t } from '@/shared/i18n';
import { Card } from '@/shared/ui/card';
import { ErrorToast } from '@/shared/ui/ErrorToast';

import { CARD_OPEN_ATTRIBUTE, listingParams, ratingText } from '../listing';
import type { ListingCardData } from '../types';
import { useTrySkill } from '../useTrySkill';

import { ListingLike, hasLikeTarget } from './ListingLike';
import { listingNumber, listingVersionGuid } from '../listingNumber';

const LISTING_ROUTE = '/marketplace/$kind/$listingId' as const;

export interface MarketplaceCardProps {
  readonly card: ListingCardData;
}

function CardAvatar({ card }: { readonly card: ListingCardData }): React.JSX.Element {
  if (card.iconUrl !== undefined) {
    return <Box component="img" src={card.iconUrl} alt="" sx={styles.icon} />;
  }
  // No icon: the first letter, so a catalogue full of icon-less listings is a
  // grid of distinct tiles and not a wall of the same mark.
  return (
    <Box aria-hidden sx={styles.monogram}>
      {card.name.trim().charAt(0).toUpperCase()}
    </Box>
  );
}

/** Try on a skill card (ADR-0051 amendment 1, A1.3): a new chat on the default model with this version pinned by reference. */
function CardTry({ card }: { readonly card: ListingCardData }): React.JSX.Element | null {
  const trySkill = useTrySkill();
  const listingId = listingNumber(card.id);
  const version = listingVersionGuid(card.versionId);
  if (listingId === undefined || version === undefined) return null;
  return (
    <>
      <Button
        size="small"
        variant="outlined"
        disabled={trySkill.start === undefined || trySkill.isStarting || card.delisted}
        onClick={() => trySkill.start?.({ name: card.name, pin: { listing_id: listingId, listing_version_id: version } })}
        aria-label={t('skills.try.cardLabel', 'Try {{name}}', { name: card.name })}
        data-testid="marketplace-card-try"
      >
        {t('skills.try.button', 'Try it')}
      </Button>
      {/* Why the Try did not start, e.g. no model in the project (issue 3360). */}
      <ErrorToast message={trySkill.errorMessage} onClose={trySkill.dismissError} testId="marketplace-card-try-error" />
    </>
  );
}

export const MarketplaceCard = memo(function MarketplaceCard({ card }: MarketplaceCardProps) {
  return (
    <Card interactive padding={0} gap={0} size={{ height: '12rem' }} focusTarget={`[${CARD_OPEN_ATTRIBUTE}]`} data-testid="marketplace-card">
      <Box
        component={Link<RegisteredRouter, string, typeof LISTING_ROUTE>}
        {...{ [CARD_OPEN_ATTRIBUTE]: true }}
        sx={styles.link}
        to={LISTING_ROUTE}
        params={listingParams(card)}
        data-testid={`marketplace-card-link-${card.kind}-${card.id}`}
      >
        <Box sx={styles.header}>
          <CardAvatar card={card} />
          <Box sx={styles.titles}>
            <Typography variant="headingSmall" sx={styles.title}>
              {card.name || t('marketplace.untitled', 'Untitled')}
            </Typography>
            {card.publisher !== undefined && (
              <Typography variant="bodySmall" color="text.secondary" sx={styles.title}>
                {t('marketplace.card.publisher', 'by {{name}}', { name: card.publisher })}
              </Typography>
            )}
          </Box>
          {card.hiredVersion !== undefined && (
            <Chip
              size="small"
              color="primary"
              label={t('marketplace.card.hired', 'Hired {{version}}', { version: card.hiredVersion })}
              data-testid="marketplace-card-hired"
            />
          )}
        </Box>
        <Typography variant="bodySmall" color="text.secondary" sx={styles.description}>
          {card.description}
        </Typography>
        <Box sx={styles.chips}>
          {card.requiredTypes.slice(0, 2).map((type) => (
            <Chip
              key={type}
              size="small"
              variant="outlined"
              label={t('marketplace.card.requires', 'Requires {{type}}', { type })}
            />
          ))}
          <Chip
            size="small"
            variant="outlined"
            label={t('marketplace.card.tier', 'Tier {{tier}}', { tier: card.tier })}
          />
        </Box>
        <Box sx={card.kind === 'skills' ? styles.footerWithTry : styles.footer}>
          <Typography variant="bodySmall" color="text.secondary">
            {card.version ?? ''}
          </Typography>
          <Typography variant="bodySmall" color="text.secondary">
            {ratingText(card)}
          </Typography>
          <Typography variant="bodySmall" color="text.secondary">
            {t('marketplace.card.hires', '{{count}} hires', { count: card.hires })}
          </Typography>
        </Box>
      </Box>
      {/* Beside the link, not inside it: a button in an anchor is invalid, and a like must not open the listing. */}
      <Box sx={styles.like}>
        {card.kind === 'skills' && <CardTry card={card} />}
        {hasLikeTarget(card.entityId) && (
          <ListingLike kind={card.kind} entityId={card.entityId} likes={card.likes} isLiked={card.isLiked} name={card.name} />
        )}
      </Box>
    </Card>
  );
});

const styles: Record<string, SxProps<Theme>> = {
  link: {
    height: '100%',
    overflow: 'hidden',
    boxSizing: 'border-box',
    display: 'flex',
    flexDirection: 'column',
    alignItems: 'stretch',
    justifyContent: 'space-between',
    py: 1.5,
    px: 2,
    gap: 1,
    textAlign: 'left',
    color: 'inherit',
    textDecoration: 'none',
  },
  like: { position: 'absolute', right: '1rem', bottom: '0.5rem', display: 'flex', alignItems: 'center', gap: '0.5rem' },
  header: { display: 'flex', alignItems: 'center', gap: '0.75rem', width: '100%' },
  icon: (theme: Theme) => ({ width: '2rem', height: '2rem', flexShrink: 0, borderRadius: theme.vars.shape.radiusSm }),
  monogram: (theme: Theme) => ({
    width: '2rem',
    height: '2rem',
    flexShrink: 0,
    display: 'flex',
    alignItems: 'center',
    justifyContent: 'center',
    borderRadius: theme.vars.shape.radiusSm,
    background: theme.vars.palette.background.secondary,
    color: theme.vars.palette.text.secondary,
    fontWeight: 600,
  }),
  titles: { flex: 1, minWidth: 0, display: 'flex', flexDirection: 'column' },
  chips: { display: 'flex', flexWrap: 'wrap', gap: '0.25rem' },
  title: {
    overflow: 'hidden',
    textOverflow: 'ellipsis',
    display: '-webkit-box',
    WebkitLineClamp: 1,
    WebkitBoxOrient: 'vertical',
  },
  description: {
    // The free height goes below the text, not into it: a box grown by flex shows a cut third line past the clamp.
    marginBottom: 'auto',
    overflow: 'hidden',
    display: '-webkit-box',
    WebkitLineClamp: 2,
    WebkitBoxOrient: 'vertical',
  },
  footer: {
    display: 'flex',
    alignItems: 'center',
    justifyContent: 'space-between',
    flexWrap: 'wrap',
    gap: '0.5rem',
    minHeight: '1.25rem',
    // Room for the heart, which sits beside the link at the card's corner.
    paddingRight: '3.5rem',
  },
  // Room for Try as well, beside the heart.
  footerWithTry: { display: 'flex', alignItems: 'center', justifyContent: 'space-between', flexWrap: 'wrap', gap: '0.5rem', minHeight: '1.25rem', paddingRight: '7.5rem' },
};
