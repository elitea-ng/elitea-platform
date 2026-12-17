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
 *
 * The chips themselves are the shared source chip (issue 3993), the same one
 * normal chat and the wiki chat draw.
 */
import { useState } from 'react';

import { t } from '@/shared/i18n';
import { SourceChipList, type SourceChipModel } from '@/shared/ui/source-chip';

import type { AskCitation } from '../model/useInventoryAsk';

type ChipState = 'resolving' | 'missing';

interface AskCitationsProps {
  readonly citations: readonly AskCitation[];
  readonly resolveEntity: (name: string) => Promise<string | null>;
  readonly onOpenEntity: (entityId: string) => void;
}

function entityChip(name: string, state: ChipState | undefined, onOpen: (name: string) => void): SourceChipModel {
  return {
    id: `entity:${name}`,
    kind: 'entity',
    label: name,
    disabled: state !== undefined,
    ...(state === 'missing' ? { tooltip: t('inventory.ask.citationMissing', 'Not found in this graph') } : {}),
    onClick: () => {
      onOpen(name);
    },
    testId: 'inventory-ask-citation',
    data: { 'citation-kind': 'entity', 'entity-name': name, 'citation-state': state ?? 'ready' },
  };
}

function fileChip(citation: Extract<AskCitation, { kind: 'file' }>): SourceChipModel {
  const label = `${citation.source} › ${citation.path}`;
  return {
    id: `file:${citation.source}:${citation.path}`,
    kind: 'file',
    label,
    tooltip: citation.path,
    ariaLabel: label,
    testId: 'inventory-ask-citation',
    data: { 'citation-kind': 'file' },
  };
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

  const sources = citations.map((citation) =>
    citation.kind === 'entity' ? entityChip(citation.name, states[citation.name], open) : fileChip(citation),
  );
  return <SourceChipList sources={sources} caption={false} testId="inventory-ask-citations" />;
}
