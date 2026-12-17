import Box from '@mui/material/Box';
import Chip from '@mui/material/Chip';
import Tooltip from '@mui/material/Tooltip';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { useInAppHref } from '@/shared/lib/inAppHref';

/**
 * One thing an answer cites, as a chip needs it (issue 3993). The same model
 * serves the wiki page, a code or document file, and an Inventory entity or
 * file, so normal chat, the wiki chat and Inventory Ask draw them alike.
 */
export interface SourceChipModel {
  readonly id: string;
  readonly kind: 'wiki' | 'code' | 'document' | 'entity' | 'file';
  readonly label: string;
  /** The full text a hover or focus shows (a path, a hint). */
  readonly tooltip?: string;
  /**
   * Where the chip goes. Absent, the chip is a label: a source whose exact
   * location is not known is never given a guessed link.
   */
  readonly href?: string;
  /** The `href` is a path in this app (it gets the deployment's base path) rather than another site. */
  readonly internal?: boolean;
  readonly ariaLabel?: string;
  /** A click handler, for a chip that acts instead of linking. */
  readonly onClick?: () => void;
  readonly disabled?: boolean;
  readonly testId?: string;
  readonly data?: Readonly<Record<string, string>>;
}

const chipSx = { maxWidth: '100%' } as const;
const EXTERNAL_LINK = { target: '_blank', rel: 'noopener noreferrer' } as const;
const rowSx = { display: 'flex', flexWrap: 'wrap', alignItems: 'center', gap: 1 } as const;

function dataAttributes(data: SourceChipModel['data']): Record<string, string> {
  return Object.fromEntries(Object.entries(data ?? {}).map(([key, value]) => [`data-${key}`, value]));
}

/**
 * A source chip. A link when the model carries an `href`, a button when it
 * carries `onClick`, otherwise a focusable label (so a keyboard user can read
 * its tooltip).
 */
function SourceChip({ source }: { readonly source: SourceChipModel }): React.JSX.Element {
  const path = useInAppHref(source.href ?? '');
  const href = source.href === undefined ? undefined : source.internal === true ? path : source.href;
  const common = {
    size: 'small' as const,
    variant: 'outlined' as const,
    label: source.label,
    sx: chipSx,
    disabled: source.disabled === true,
    'aria-label': source.ariaLabel,
    'data-testid': source.testId,
    ...dataAttributes(source.data),
  };
  let chip: React.JSX.Element;
  if (href !== undefined) {
    const external = source.internal !== true;
    chip = (
      <Chip
        {...common}
        component="a"
        href={href}
        clickable
        {...(external ? EXTERNAL_LINK : {})}
      />
    );
  } else if (source.onClick !== undefined) {
    chip = <Chip {...common} onClick={source.onClick} />;
  } else {
    chip = <Chip {...common} tabIndex={0} />;
  }
  if (source.tooltip === undefined) return chip;
  // A disabled chip takes no pointer events, so the tooltip hangs on a span.
  return <Tooltip title={source.tooltip}>{source.disabled === true ? <span>{chip}</span> : chip}</Tooltip>;
}

interface SourceChipListProps {
  readonly sources: readonly SourceChipModel[];
  /** Show the "Sources" caption. Default true. */
  readonly caption?: boolean;
  readonly testId?: string;
}

/** A row of source chips, under an answer. Nothing when there are none. */
export function SourceChipList({ sources, caption = true, testId = 'source-chip-list' }: SourceChipListProps): React.JSX.Element | null {
  if (sources.length === 0) return null;
  return (
    <Box sx={rowSx} data-testid={testId}>
      {caption && (
        <Typography variant="bodySmall" sx={(theme) => ({ color: theme.vars.palette.role.text })}>
          {t('shared.sourceChip.sources', 'Sources')}
        </Typography>
      )}
      {sources.map((source) => (
        <SourceChip key={source.id} source={source} />
      ))}
    </Box>
  );
}
