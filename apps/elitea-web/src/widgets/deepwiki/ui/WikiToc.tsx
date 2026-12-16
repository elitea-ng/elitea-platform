/**
 * "On this page" (issue 3986): the page's H2 and H3 headings, from the
 * document model's heading TOKENS — never a regex over the text, so a `#`
 * line inside fenced code is never an entry, and every label is the model's
 * clean one (no line ranges, backticks or source markers).
 *
 * Two forms: a rail beside the page from 1200px, and below that a menu under
 * the page title. The rail keeps a slot under the list for the "Ask about
 * this page" box (C1).
 */
import { useState } from 'react';

import ExpandMoreIcon from '@mui/icons-material/ExpandMore';
import Box from '@mui/material/Box';
import Menu from '@mui/material/Menu';
import MenuItem from '@mui/material/MenuItem';
import type { SxProps, Theme } from '@mui/material/styles';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { BaseBtn } from '@/shared/ui/BaseBtn';

export interface TocEntry {
  readonly slug: string;
  readonly label: string;
  readonly depth: number;
}

interface WikiTocProps {
  readonly entries: readonly TocEntry[];
  /** The heading the reader is in (scroll-spy). */
  readonly active: string | null;
  readonly onSelect: (slug: string) => void;
}

/** H2 and H3 only: the title is the page, and deeper levels are noise in a rail. */
export function tocEntries(headings: readonly TocEntry[]): TocEntry[] {
  return headings
    .filter((heading) => (heading.depth === 2 || heading.depth === 3) && heading.label !== '')
    .map(({ slug, label, depth }) => ({ slug, label, depth }));
}

const titleSx: SxProps<Theme> = { color: 'role.textMuted', marginBottom: 1 };
const listSx: SxProps<Theme> = { listStyle: 'none', margin: 0, padding: 0, display: 'grid', gap: 0.5 };

function entrySx(depth: number, current: boolean): SxProps<Theme> {
  return (theme: Theme) => ({
    display: 'block',
    paddingInlineStart: theme.spacing(depth === 3 ? 3 : 1),
    paddingInlineEnd: theme.spacing(1),
    paddingY: theme.spacing(0.5),
    borderInlineStartWidth: '0.125rem',
    borderInlineStartStyle: 'solid',
    borderInlineStartColor: current ? theme.vars.palette.role.primary : 'transparent',
    color: current ? theme.vars.palette.role.text : theme.vars.palette.role.textMuted,
    textDecoration: 'none',
    overflowWrap: 'anywhere',
    '&:hover': { color: theme.vars.palette.role.text },
    '&:focus-visible': { outline: `0.125rem solid ${theme.vars.palette.focus.ring}`, outlineOffset: '0.0625rem' },
  });
}

export function WikiTocRail({
  entries,
  active,
  onSelect,
  children,
}: WikiTocProps & { readonly children?: React.ReactNode }): React.JSX.Element {
  const label = t('deepwiki.toc.title', 'On this page');
  return (
    <Box component="nav" aria-label={label} data-testid="wiki-toc">
      {entries.length === 0 ? null : (
        <>
          <Typography variant="labelSmall" component="p" sx={titleSx}>
            {label}
          </Typography>
          <Box component="ul" sx={listSx}>
            {entries.map((entry) => (
              <li key={entry.slug}>
                <Typography
                  component="a"
                  variant="bodySmall"
                  href={`#${encodeURIComponent(entry.slug)}`}
                  aria-current={entry.slug === active ? 'location' : undefined}
                  sx={entrySx(entry.depth, entry.slug === active)}
                  data-testid="wiki-toc-entry"
                  data-slug={entry.slug}
                  onClick={(event: React.MouseEvent) => {
                    event.preventDefault();
                    onSelect(entry.slug);
                  }}
                >
                  {entry.label}
                </Typography>
              </li>
            ))}
          </Box>
        </>
      )}
      {/* The "Ask about this page" box (C1) goes here. */}
      {children}
    </Box>
  );
}

/** Below 1200px: "On this page ▾" under the title. Nothing for a page with no sections. */
export function WikiTocMenu({ entries, active, onSelect }: WikiTocProps): React.JSX.Element | null {
  const [anchor, setAnchor] = useState<HTMLElement | null>(null);
  if (entries.length === 0) return null;
  const close = (): void => {
    setAnchor(null);
  };
  return (
    <>
      <BaseBtn
        variant="tertiary"
        size="small"
        endIcon={<ExpandMoreIcon fontSize="small" />}
        aria-haspopup="menu"
        onClick={(event: React.MouseEvent<HTMLElement>) => {
          setAnchor(event.currentTarget);
        }}
        data-testid="wiki-toc-menu"
      >
        {t('deepwiki.toc.title', 'On this page')}
      </BaseBtn>
      <Menu anchorEl={anchor} open={anchor !== null} onClose={close}>
        {entries.map((entry) => (
          <MenuItem
            key={entry.slug}
            selected={entry.slug === active}
            sx={{ paddingInlineStart: entry.depth === 3 ? 4 : 2 }}
            onClick={() => {
              close();
              onSelect(entry.slug);
            }}
            data-testid="wiki-toc-menu-entry"
          >
            {entry.label}
          </MenuItem>
        ))}
      </Menu>
    </>
  );
}
