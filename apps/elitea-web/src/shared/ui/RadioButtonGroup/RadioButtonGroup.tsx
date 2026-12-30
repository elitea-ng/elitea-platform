import type { ChangeEvent, ReactElement, ReactNode } from 'react';
import { Fragment, useCallback } from 'react';

import Box from '@mui/material/Box';
import FormControlLabel from '@mui/material/FormControlLabel';
import RadioGroup from '@mui/material/RadioGroup';
import Typography from '@mui/material/Typography';

import { BaseCheckbox } from '../BaseCheckbox';
import { InfoLabelWithTooltip } from '../InfoLabelWithTooltip';
import { t } from '@/shared/i18n';

/** @public shared/ui component API. */
export interface RadioButtonGroupItem {
  value: string;
  label: ReactNode;
  description?: ReactNode;
  /** Rendered as an info-icon tooltip next to `label` (composes `InfoLabelWithTooltip`). */
  info?: ReactNode;
  disabled?: boolean;
  /**
   * What stands under this option, outside its label: a note, a warning, the fields that belong to it. Not a radio
   * button: inside this group it would become one of its options.
   */
  after?: ReactNode;
  /** The test id of the option, on its label with the radio button. */
  testId?: string;
}

interface CommonProps {
  value?: string;
  defaultValue?: string;
  onChange: (value: string) => void;
  items: readonly RadioButtonGroupItem[];
  disabled?: boolean;
  size?: 'small' | 'medium';
  'data-testid'?: string;
}

type DirectionProps =
  | { direction?: 'row'; wrapRow?: boolean; columnGap?: string }
  /** One option under another. The distances of a row mean nothing here. */
  | { direction: 'column'; wrapRow?: never; columnGap?: never };

/** The group's accessible name, from one source — see this component's doc comment for why it is required. */
type NameProps =
  | { 'aria-label'?: string; 'aria-labelledby'?: never }
  /** The id of a heading the person sees. */
  | { 'aria-labelledby': string; 'aria-label'?: never };

/** @public shared/ui component API. */
export type RadioButtonGroupProps = CommonProps & DirectionProps & NameProps;

/** The padding MUI gives a radio button: with it, the first line of a label with a description is level with the button. */
const BUTTON_PADDING = '0.5625rem';
const describedSx = { alignItems: 'flex-start' } as const;

/** A label with no description and no hint is handed over as it is, so it takes the look of `FormControlLabel`. */
function columnLabel({ label, info, description }: RadioButtonGroupItem): ReactNode {
  if (info === undefined && description === undefined) return label;
  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', ...(description !== undefined && { paddingTop: BUTTON_PADDING }) }}>
      <InfoLabelWithTooltip
        label={label}
        tooltip={info}
        inline
      />
      {description !== undefined && (
        <Typography
          component="div"
          variant="bodySmall"
        >
          {description}
        </Typography>
      )}
    </Box>
  );
}

/**
 * A row or a column of labelled radio options, each with an optional description line
 * and an optional info-tooltip icon. Ported from
 * `apps/elitea-ui/src/[fsd]/shared/ui/checkbox/RadioButtonGroup.jsx`,
 * composing this unit's own `BaseCheckbox` (`mode="radio"`) and
 * `InfoLabelWithTooltip` rather than a bespoke label+icon layout — the
 * baseline hand-rolled both.
 *
 * Accessibility fix, not in the baseline: the baseline's `RadioGroup` sets
 * `aria-labelledby="radio-buttons-group-label"`, an id no element in the
 * component (or, in every baseline call site, its caller) actually carries
 * — axe's `aria-valid-attr-value` rule rejects an `aria-labelledby`
 * pointing at nothing, and the group is left with no accessible name
 * either way. `'aria-label'` is a real (optional) prop instead, applied
 * directly to the `RadioGroup`.
 *
 * The group has no `name` of ours: `RadioGroup` makes one for each group. With
 * one shared name the browser sees two groups on a page as one: a screen reader
 * hears no choice in the first, Tab goes past it, and an arrow key leaves it.
 */
export function RadioButtonGroup({
  value,
  defaultValue,
  onChange,
  items,
  wrapRow = false,
  columnGap,
  disabled,
  direction = 'row',
  size,
  'aria-label': ariaLabel,
  'aria-labelledby': ariaLabelledBy,
  'data-testid': testId,
}: RadioButtonGroupProps): ReactNode {
  const handleChange = useCallback(
    (event: ChangeEvent<HTMLInputElement>) => {
      onChange(event.target.value);
    },
    [onChange],
  );

  const group = {
    ...(ariaLabelledBy !== undefined
      ? { 'aria-labelledby': ariaLabelledBy }
      : { 'aria-label': ariaLabel ?? t('shared.ui.radioButtonGroup.groupLabel', 'Options') }),
    'data-testid': testId,
    defaultValue,
    value,
    onChange: handleChange,
  };
  const control = (item: RadioButtonGroupItem): ReactElement => (
    <BaseCheckbox
      mode="radio"
      disabled={item.disabled || disabled}
      size={size}
    />
  );

  if (direction === 'column') {
    return (
      <RadioGroup {...group}>
        {items.map((item) => (
          <Fragment key={item.value}>
            <FormControlLabel
              value={item.value}
              control={control(item)}
              label={columnLabel(item)}
              data-testid={item.testId}
              {...(item.description !== undefined && { sx: describedSx })}
            />
            {item.after}
          </Fragment>
        ))}
      </RadioGroup>
    );
  }

  return (
    <RadioGroup {...group}>
      <Box
        sx={{
          display: 'flex',
          flexDirection: 'row',
          alignItems: 'center',
          rowGap: 0,
          columnGap: columnGap ?? '1.5rem',
          flexWrap: wrapRow ? 'wrap' : 'nowrap',
        }}
      >
        {items.map((item) => (
          <Box
            key={item.value}
            sx={{ display: 'flex', flexDirection: 'column' }}
          >
            <FormControlLabel
              sx={{ alignItems: 'flex-start', mb: '0.5rem' }}
              value={item.value}
              control={control(item)}
              data-testid={item.testId}
              label={
                <Box sx={{ display: 'flex', flexDirection: 'column' }}>
                  <InfoLabelWithTooltip
                    label={item.label}
                    tooltip={item.info}
                    variant="bodyMedium"
                  />
                  {item.description !== undefined && (
                    <Typography
                      component="div"
                      variant="bodySmall"
                    >
                      {item.description}
                    </Typography>
                  )}
                </Box>
              }
            />
            {item.after}
          </Box>
        ))}
      </Box>
    </RadioGroup>
  );
}
