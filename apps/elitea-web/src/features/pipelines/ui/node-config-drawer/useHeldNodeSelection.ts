import { useCallback, useEffect, useState } from 'react';

import { isNodeYamlInvalid, setNodeYamlInvalid } from '@/shared/lib/nodeYamlInvalid';

export interface HeldNodeSelection {
  /** The node the panel shows: the selection, except while invalid node YAML holds the panel on the previous node. */
  readonly shownId: string | null;
  /** `true` while a different selection waits on the Invalid node YAML dialog. */
  readonly blocked: boolean;
  readonly keepEditing: () => void;
  readonly discard: () => void;
}

/**
 * Selecting another node (or none) while the shown node's YAML view is invalid would drop the text silently (#3785).
 * The panel stays on the node being edited until the user chooses; Keep editing re-selects it, Discard moves on.
 */
export function useHeldNodeSelection(selectedNodeId: string | null, onSelectNode: (id: string | null) => void): HeldNodeSelection {
  const [shownId, setShownId] = useState<string | null>(selectedNodeId);
  const [blocked, setBlocked] = useState(false);

  useEffect(() => {
    if (selectedNodeId === shownId) {
      setBlocked(false);
    } else if (isNodeYamlInvalid()) {
      setBlocked(true);
    } else {
      setShownId(selectedNodeId);
    }
  }, [selectedNodeId, shownId]);

  const keepEditing = useCallback(() => {
    setBlocked(false);
    onSelectNode(shownId);
  }, [onSelectNode, shownId]);

  const discard = useCallback(() => {
    setNodeYamlInvalid(false);
    setBlocked(false);
    setShownId(selectedNodeId);
  }, [selectedNodeId]);

  return { shownId, blocked, keepEditing, discard };
}
