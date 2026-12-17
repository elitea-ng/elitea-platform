/**
 * The inspector's Details tab: the selected entity, its relations, and a
 * neighbour click that selects the neighbour. The same pane the Entities tab
 * shows, so the two read one entity the same way.
 */
import { EntityDetail, type EntityDetailView } from '@/features/inventory-browser';

export function EntityDetailPane({
  detail,
  onOpen,
}: {
  readonly detail: EntityDetailView;
  readonly onOpen: (id: string) => void;
}): React.JSX.Element {
  return (
    <EntityDetail
      entity={detail.entity}
      neighbours={detail.neighbours}
      isPending={detail.isPending}
      error={detail.error}
      onOpenNeighbour={onOpen}
    />
  );
}
