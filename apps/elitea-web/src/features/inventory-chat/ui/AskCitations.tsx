/**
 * The row of things an answer cites, under the answer.
 *
 * AN ENTITY CHIP IS A LINK into the graph, but only once the graph confirms
 * it. The engine cites every backticked span as an entity name, so a click
 * first resolves the name (`resolveEntity`, through `get_entity`): a name the
 * graph holds opens BY ITS ID; one it does not hold turns the chip into a
 * disabled "not in this graph" label instead of closing the drawer onto a
 * "not found" pane.
 *
 * A FILE CHIP is a label for now — `source › path`, the full path in its
 * tooltip — because there is no file viewer to open it in yet. It takes focus
 * so a keyboard user can read that tooltip too.
 */
import { useState } from 'react';

import Box from '@mui/material/Box';
import Chip from '@mui/material/Chip';
import Tooltip from '@mui/material/Tooltip';

import { t } from '@/shared/i18n';

import type { AskCitation } from '../model/useInventoryAsk';

const rowSx = { display: 'flex', flexWrap: 'wrap', gap: 1 } as const;
const chipSx = { maxWidth: '100%' } as const;

type ChipState = 'resolving' | 'missing';

interface AskCitationsProps {
  readonly citations: readonly AskCitation[];
  readonly resolveEntity: (name: string) => Promise<string | null>;
  readonly onOpenEntity: (entityId: string) => void;
}

interface EntityChipProps {
  readonly name: string;
  readonly state: ChipState | undefined;
  readonly onOpen: (name: string) => void;
}

function EntityChip({ name, state, onOpen }: EntityChipProps): React.JSX.Element {
  const chip = (
    <Chip
      size="small"
      variant="outlined"
      label={name}
      sx={chipSx}
      disabled={state !== undefined}
      data-testid="inventory-ask-citation"
      data-citation-kind="entity"
      data-entity-name={name}
      data-citation-state={state ?? 'ready'}
      onClick={() => {
        onOpen(name);
      }}
    />
  );
  if (state !== 'missing') return chip;
  // A disabled chip takes no pointer events, so the tooltip hangs on a span.
  return (
    <Tooltip title={t('inventory.ask.citationMissing', 'Not found in this graph')}>
      <span>{chip}</span>
    </Tooltip>
  );
}

export function AskCitations({
  citations,
  resolveEntity,
  onOpenEntity,
}: AskCitationsProps): React.JSX.Element | null {
  const [states, setStates] = useState<Readonly<Record<string, ChipState>>>({});

  if (citations.length === 0) return null;

  const open = (name: string) => {
    setStates((current) => ({ ...current, [name]: 'resolving' }));
    void resolveEntity(name).then((entityId) => {
      if (entityId === null) {
        setStates((current) => ({ ...current, [name]: 'missing' }));
        return;
      }
      setStates((current) => Object.fromEntries(Object.entries(current).filter(([key]) => key !== name)));
      onOpenEntity(entityId);
    });
  };

  return (
    <Box sx={rowSx} data-testid="inventory-ask-citations">
      {citations.map((citation) =>
        citation.kind === 'entity' ? (
          <EntityChip
            key={`entity:${citation.name}`}
            name={citation.name}
            state={states[citation.name]}
            onOpen={open}
          />
        ) : (
          <Tooltip key={`file:${citation.source}:${citation.path}`} title={citation.path}>
            <Chip
              size="small"
              variant="outlined"
              label={`${citation.source} › ${citation.path}`}
              sx={chipSx}
              tabIndex={0}
              aria-label={`${citation.source} › ${citation.path}`}
              data-testid="inventory-ask-citation"
              data-citation-kind="file"
            />
          </Tooltip>
        ),
      )}
    </Box>
  );
}
