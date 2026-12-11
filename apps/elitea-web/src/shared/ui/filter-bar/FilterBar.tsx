import { useLayoutEffect, useRef, type ReactNode } from 'react';

import Box from '@mui/material/Box';
import Button from '@mui/material/Button';

import { t } from '@/shared/i18n';

/** The button that clears all filters. Give it only while a filter is on. */
export interface FilterBarClear {
  readonly onClear: () => void;
  /** The default is “Clear filters”. A screen can keep its own words. */
  readonly label?: string | undefined;
  readonly 'data-testid'?: string | undefined;
}

export interface FilterBarProps {
  /** The filter controls, in reading order. Each control has its own label. */
  readonly children: ReactNode;
  /** The accessible name of the filter group. */
  readonly 'aria-label': string;
  /** Use start when a control has a help line below its field. */
  readonly align?: 'center' | 'start' | undefined;
  /** The caller decides when a filter is on. */
  readonly clear?: FilterBarClear | undefined;
  readonly 'data-testid'?: string | undefined;
}

const FOCUSABLE =
  ':is(input, select, textarea, button, [tabindex]):not([tabindex="-1"], [aria-hidden="true"], input[type="hidden"], :disabled)';
const OUT_OF_ORDER = '[inert], [hidden], [aria-hidden="true"]';

/** Focus the first control a keyboard user can reach; skip controls that cannot take focus. */
function focusFirstControl(root: HTMLElement) {
  for (const control of root.querySelectorAll<HTMLElement>(FOCUSABLE)) {
    if (control.closest(OUT_OF_ORDER)) continue;
    control.focus();
    if (control.ownerDocument.activeElement === control) return;
  }
}

/** A named row of filter controls that wraps (ADR-0062 decision 4). */
export function FilterBar({
  children,
  'aria-label': ariaLabel,
  align = 'center',
  clear,
  'data-testid': dataTestId,
}: FilterBarProps) {
  const rootRef = useRef<HTMLDivElement>(null);
  const restoreFocus = useRef(false);

  // The request stays armed until the button leaves, so a render that still shows it does not drop it.
  useLayoutEffect(() => {
    const root = rootRef.current;
    if (!restoreFocus.current || clear || !root) return;
    restoreFocus.current = false;
    const active = root.ownerDocument.activeElement;
    if (active && active !== root.ownerDocument.body) return;
    focusFirstControl(root);
  });

  return (
    <Box
      ref={rootRef}
      // oxlint-disable-next-line jsx-a11y/prefer-tag-over-role -- The design requires a group without fieldset styles.
      role="group"
      aria-label={ariaLabel}
      data-testid={dataTestId}
      sx={{
        display: 'flex',
        flexWrap: 'wrap',
        gap: 1.5,
        alignItems: align === 'start' ? 'flex-start' : 'center',
      }}
    >
      {children}
      {clear ? (
        <Button
          size="small"
          variant="text"
          onClick={(event) => {
            // detail 0 is a keyboard activation; a tap must not open the soft keyboard in a search field.
            restoreFocus.current =
              event.detail === 0 && event.currentTarget === event.currentTarget.ownerDocument.activeElement;
            clear.onClear();
          }}
          onBlur={(event) => {
            if (event.relatedTarget) restoreFocus.current = false;
          }}
          data-testid={clear['data-testid']}
          sx={align === 'start' ? { mt: 0.5 } : undefined}
        >
          {clear.label?.trim() ? clear.label : t('shared.ui.filterBar.clear', 'Clear filters')}
        </Button>
      ) : null}
    </Box>
  );
}
