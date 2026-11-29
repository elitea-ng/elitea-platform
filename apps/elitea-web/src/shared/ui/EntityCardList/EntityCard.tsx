import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import Divider from '@mui/material/Divider';
import Tooltip from '@mui/material/Tooltip';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import { cardGradientSx } from '@/shared/lib/cardGradient';
import { t } from '@/shared/i18n';
import { BaseCheckbox } from '@/shared/ui/BaseCheckbox';

import { EntityCardAuthors } from './EntityCardAuthors';
import { EntityCardTags } from './EntityCardTags';
import type { EntityListItem, EntityListTag } from './model';
import { useEntityRowSlot } from './rowSlot';
import { useSelectableRow } from './selection';

/**
 * One entity card in a list page's grid — the port of
 * `apps/elitea-ui/src/components/Card.jsx`.
 *
 * Every number below was MEASURED on the live production app
 * (next.elitea.ai, `/app/agents/all`, 2000px viewport) rather than read off
 * the source, because `Card.jsx`'s inner `<MuiCard display: inline>` makes
 * its declared `margin: 0.625rem 1.375rem` a no-op — the content box lays
 * out flush with the card, and reading the source literally would have
 * inset everything by 22px that production does not inset:
 *
 *  - card box `7rem` tall, gradient fill + 1px gradient border
 *    (`shared/lib/cardGradient`). DISCLOSED DEVIATION: production's radius
 *    is 12px and the brand pack has no 12px token (`radiusSm|Md|Lg` are
 *    4/8/16), so `radiusLg` is used — the same 4px-over choice
 *    `shared/lib/cardGradient` and `shared/ui/GradientIconWrapper` already
 *    made, and R-T10 bans the ad-hoc literal that would close the gap;
 *  - top section `4.5rem` tall, `1.25rem` padding all round, `1rem` gap,
 *    items centred;
 *  - icon tile `2.25rem` circle holding a `1rem` glyph;
 *  - title `headingSmall` (14px/24px/600), two-line clamp;
 *  - bottom section `2.5rem` tall, padding `0 0.75rem 0 1.125rem`, `0.5rem`
 *    gap, items top-aligned, holding a `1.75rem`-tall row of author avatars
 *    and tag chips.
 *
 * The TITLE is the card's button, not the card: the card shows more text than
 * its name (authors, tags), and a widget's visible text must sit inside its
 * accessible name (WCAG 2.5.3). A click anywhere on the card still opens it:
 * the title's click bubbles to the card's own handler. The bottom row's tag
 * chips stay siblings of the button, never nested inside it.
 */
export interface EntityCardProps {
  readonly item: EntityListItem;
  /** Top-right slot — publish/like/pin/status affordances the owning page composes. */
  readonly actions?: ReactNode;
  readonly onTagClick?: (tag: EntityListTag) => void;
  /** Overrides the `entity-card` test id — `pages/toolkits` keeps `toolkit-card`, which its Playwright journeys already select on. */
  readonly 'data-testid'?: string;
}

function hasRenderableCornerAction(node: ReactNode): boolean {
  return node !== undefined && node !== null && node !== false;
}

export function EntityCard({ item, actions, onTagClick, 'data-testid': dataTestId = 'entity-card' }: EntityCardProps): ReactNode {
  const row = useSelectableRow(item.id, item.onClick);
  const rowAction = useEntityRowSlot()?.renderCardAction(item);
  const hasCornerActions = hasRenderableCornerAction(actions) || hasRenderableCornerAction(rowAction);

  return (
    <Box
      data-testid={dataTestId}
      data-selected={row.selected ? 'true' : undefined}
      onClick={row.activate}
      sx={cardSx(item.onClick !== undefined, row.selected)}
    >
      {row.selectable && (
        <CardSelectBox
          name={item.name}
          selected={row.selected}
          onToggle={row.toggle}
        />
      )}
      {hasCornerActions && (
        <Box data-entity-card-corner-actions="" sx={actionsSx}>
          {actions}
          {rowAction}
        </Box>
      )}
      <Box sx={topRowSx(hasCornerActions)}>
        <Box
          data-testid="entity-card-icon"
          sx={iconTileSx}
        >
          {item.icon}
        </Box>
        <Tooltip
          title={item.description === undefined || item.description === '' ? item.name : `${item.name} — ${item.description}`}
          placement="top"
          enterDelay={1000}
          enterNextDelay={1000}
          describeChild
        >
          <Typography
            component="button"
            type="button"
            variant="headingSmall"
            data-testid="entity-card-name"
            data-entity-card-open=""
            sx={titleSx}
          >
            {item.name}
          </Typography>
        </Tooltip>
      </Box>
      <CardBottomRow
        item={item}
        {...(onTagClick === undefined ? {} : { onTagClick })}
      />
    </Box>
  );
}

/** The card's bottom row: the author avatars and tag chips, then the status badge and the fork marker. */
function CardBottomRow({ item, onTagClick }: { readonly item: EntityListItem; readonly onTagClick?: (tag: EntityListTag) => void }): ReactNode {
  const authors = item.authors ?? [];
  const tags = item.tags ?? [];
  const hasBottomDivider = authors.length > 0 && tags.length > 0;
  return (
      <Box sx={bottomRowSx}>
        <Box sx={bottomLeftSx}>
          <EntityCardAuthors authors={authors} />
          {hasBottomDivider && (
            <Divider
              data-testid="entity-card-section-divider"
              orientation="vertical"
              flexItem
              sx={sectionDividerSx}
            />
          )}
          <EntityCardTags
            tags={tags}
            {...(onTagClick === undefined ? {} : { onTagClick })}
          />
        </Box>
        {item.badge !== undefined && (
          <Typography
            component="span"
            variant="labelSmall"
            data-testid="entity-card-status"
            sx={badgeSx}
          >
            {item.badge}
          </Typography>
        )}
        {item.forkedFrom !== undefined && (
          /*
           * #915, corrected: a MARKER, not a control.
           *
           * The card was once `role="button"` itself, and axe's
           * `nested-interactive` — impact "serious", and a rule this app's
           * `checkA11y` E2E fixture does NOT disable — fails any focusable
           * widget nested inside one. The first cut made this a
           * focusable `role="link"`, which broke `agents.lifecycle.spec.ts`'s
           * a11y check on every dashboard that renders a forked row.
           *
           * The origin is still REACHABLE, as a real link, from the TABLE
           * view (`EntityListTable.tsx`): a table row is a plain `<tr>` with
           * an onClick, not a widget role, so a link inside it nests nothing.
           * Here the indicator states the fact and says where to act on it.
           */
          <Tooltip
            title={t('shared.entityList.forkedFromTooltip', 'Forked from another entity. Switch to the table view to open the original.')}
            placement="top"
          >
            <Typography
              component="span"
              variant="bodySmall"
              data-testid="entity-card-forked-from"
              sx={forkedFromSx}
            >
              {t('shared.entityList.forkedFrom', 'Forked from')}
            </Typography>
          </Tooltip>
        )}
      </Box>
  );
}

/** The selection checkbox in a card's top-left corner. Its clicks never reach the card behind it. */
export function CardSelectBox({ name, selected, onToggle }: { readonly name: string; readonly selected: boolean; readonly onToggle: () => void }): ReactNode {
  return (
    <Box
      data-entity-select=""
      sx={selectBoxSx(selected)}
      onClick={(event) => {
        event.stopPropagation();
      }}
    >
      <BaseCheckbox
        size="small"
        checked={selected}
        data-testid="entity-card-select"
        aria-label={t('shared.entityList.select', 'Select {{name}}', { name })}
        onChange={onToggle}
      />
    </Box>
  );
}

function cardSx(clickable: boolean, selected: boolean): SxProps<Theme> {
  return (theme: Theme) => ({
    ...cardGradientSx(theme),
    ...(selected ? { outline: `0.125rem solid ${theme.vars.palette.border.flowNode}`, outlineOffset: '-0.125rem' } : {}),
    boxSizing: 'border-box',
    width: '100%',
    height: '7rem',
    display: 'flex',
    flexDirection: 'column',
    cursor: clickable ? 'pointer' : 'default',
    '&:hover [data-entity-select]': { opacity: 1 },
    '&:has([data-entity-card-open]:focus-visible)': {
      outline: `0.125rem solid ${theme.vars.palette.border.lines}`,
      outlineOffset: '0.125rem',
    },
  });
}

/** The selection checkbox: in the card's top-left corner, drawn while the card is hovered, focused or selected. */
function selectBoxSx(selected: boolean): SxProps<Theme> {
  return (theme: Theme) => ({
    position: 'absolute',
    top: theme.spacing(0.25),
    left: theme.spacing(0.25),
    zIndex: 1,
    opacity: selected ? 1 : 0,
    '&:focus-within': { opacity: 1 },
  });
}

/** `Card.jsx`'s `topRightSection`: `0.75rem` in from the top-right corner. */
const actionsSx: SxProps<Theme> = (theme: Theme) => ({
  position: 'absolute',
  top: theme.spacing(1.5),
  right: theme.spacing(1.5),
  display: 'flex',
  alignItems: 'center',
  gap: theme.spacing(0.25),
  zIndex: 1,
});

function topRowSx(hasCornerActions: boolean): SxProps<Theme> {
  return (theme: Theme) => ({
    boxSizing: 'border-box',
    display: 'flex',
    flexDirection: 'row',
    alignItems: 'center',
    gap: theme.spacing(2),
    height: '4.5rem',
    width: '100%',
    padding: theme.spacing(2.5),
    ...(hasCornerActions ? { paddingRight: theme.spacing(9) } : {}),
    minWidth: 0,
  });
}

/** `components/EntityIcon.jsx`'s round gradient frame — 2.25rem with a 1rem glyph. */
const iconTileSx: SxProps<Theme> = (theme: Theme) => ({
  flexShrink: 0,
  width: '2.25rem',
  height: '2.25rem',
  borderRadius: theme.vars.shape.radiusPill,
  position: 'relative',
  overflow: 'hidden',
  display: 'flex',
  alignItems: 'center',
  justifyContent: 'center',
  background: theme.vars.palette.background.icon.entityGradient,
  color: theme.vars.palette.icon.fill.default,
  '& > svg': { width: '1rem', height: '1rem' },
  '&::before': {
    content: '""',
    position: 'absolute',
    inset: 0,
    borderRadius: theme.vars.shape.radiusPill,
    padding: '0.0625rem',
    background: theme.vars.palette.background.icon.entityBorderGradient,
    // Masks read only the alpha channel, so an always-opaque `currentColor`
    // paints the same mask a raw `#fff` would (R-T1: no colour literals).
    WebkitMask: 'linear-gradient(currentColor 0 0) content-box, linear-gradient(currentColor 0 0)',
    WebkitMaskComposite: 'xor',
    maskComposite: 'exclude',
    pointerEvents: 'none',
  },
});

/** `Card.jsx`'s `cardTitle`: two-line clamp, `text.secondary` (white in the dark scheme). */
const titleSx: SxProps<Theme> = (theme: Theme) => ({
  // A bare `<button>`: no UA chrome, the card's own cursor, the ring on the card.
  appearance: 'none',
  border: 0,
  padding: 0,
  margin: 0,
  background: 'none',
  textAlign: 'start',
  cursor: 'inherit',
  '&:focus-visible': { outline: 'none' },
  color: theme.vars.palette.text.secondary,
  minWidth: 0,
  maxHeight: '3rem',
  wordBreak: 'break-word',
  overflow: 'hidden',
  textOverflow: 'ellipsis',
  display: '-webkit-box',
  WebkitBoxOrient: 'vertical',
  WebkitLineClamp: '2',
});

const bottomRowSx: SxProps<Theme> = (theme: Theme) => ({
  boxSizing: 'border-box',
  display: 'flex',
  flexDirection: 'row',
  justifyContent: 'space-between',
  alignItems: 'flex-start',
  gap: theme.spacing(1),
  height: '2.5rem',
  width: '100%',
  padding: `0 ${theme.spacing(1.5)} 0 ${theme.spacing(2.25)}`,
  minWidth: 0,
});

const bottomLeftSx: SxProps<Theme> = (theme: Theme) => ({
  display: 'flex',
  alignItems: 'center',
  gap: theme.spacing(1),
  height: '1.75rem',
  minWidth: 0,
  overflow: 'hidden',
  flex: 1,
});

const sectionDividerSx: SxProps<Theme> = { height: '0.9375rem', alignSelf: 'center' };

/** #915's "Forked from" marker — the bottom row's right-hand slot, unused until now (`bottomRowSx`'s `justifyContent: 'space-between'` already reserved it). Deliberately NOT styled as a link: it is not one here (see the JSX's own comment); the table view carries the clickable copy. */
const forkedFromSx: SxProps<Theme> = (theme: Theme) => ({
  flexShrink: 0,
  alignSelf: 'center',
  color: theme.vars.palette.text.secondary,
  whiteSpace: 'nowrap',
});

/** The status badge: a pill with its word in it, in the bottom row's right-hand slot. */
const badgeSx: SxProps<Theme> = (theme: Theme) => ({
  flexShrink: 0,
  alignSelf: 'center',
  paddingInline: theme.spacing(1),
  paddingBlock: theme.spacing(0.25),
  borderRadius: theme.vars.shape.radiusPill,
  border: `1px solid ${theme.vars.palette.border.lines}`,
  color: theme.vars.palette.text.secondary,
  whiteSpace: 'nowrap',
});
