/**
 * The row of things an answer cites, under the answer.
 *
 * AN ENTITY CHIP IS A LINK into the graph: it opens the entity by the name the
 * answer used, which `get_entity` resolves as it resolves an id. A FILE CHIP
 * is a label for now — `source › path`, the full path in its tooltip — because
 * there is no file viewer to open it in yet.
 */
import Box from '@mui/material/Box';
import Chip from '@mui/material/Chip';
import Tooltip from '@mui/material/Tooltip';

import type { AskCitation } from '../model/useInventoryAsk';

const rowSx = { display: 'flex', flexWrap: 'wrap', gap: 1 } as const;
const chipSx = { maxWidth: '100%' } as const;

interface AskCitationsProps {
  readonly citations: readonly AskCitation[];
  readonly onOpenEntity: (entityName: string) => void;
}

export function AskCitations({ citations, onOpenEntity }: AskCitationsProps): React.JSX.Element | null {
  if (citations.length === 0) return null;
  return (
    <Box sx={rowSx} data-testid="inventory-ask-citations">
      {citations.map((citation) =>
        citation.kind === 'entity' ? (
          <Chip
            key={`entity:${citation.name}`}
            size="small"
            variant="outlined"
            label={citation.name}
            sx={chipSx}
            data-testid="inventory-ask-citation"
            data-citation-kind="entity"
            data-entity-name={citation.name}
            onClick={() => {
              onOpenEntity(citation.name);
            }}
          />
        ) : (
          <Tooltip key={`file:${citation.source}:${citation.path}`} title={citation.path}>
            <Chip
              size="small"
              variant="outlined"
              label={`${citation.source} › ${citation.path}`}
              sx={chipSx}
              data-testid="inventory-ask-citation"
              data-citation-kind="file"
            />
          </Tooltip>
        ),
      )}
    </Box>
  );
}
