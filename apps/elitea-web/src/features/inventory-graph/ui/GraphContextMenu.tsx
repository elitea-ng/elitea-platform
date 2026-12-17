/**
 * The node menu (#3972): right-click, or a long press on touch. Expand one,
 * two or three hops; hide the node; ask about it; open it in the list.
 */
import Divider from '@mui/material/Divider';
import Menu from '@mui/material/Menu';
import MenuItem from '@mui/material/MenuItem';

import { t } from '@/shared/i18n';

/** Where the menu opened, and for which node. */
export interface GraphMenuAnchor {
  readonly id: string;
  readonly x: number;
  readonly y: number;
}

/** What the menu's items do. */
interface GraphMenuActions {
  readonly onExpand: (id: string, depth: number) => void;
  readonly onHide: (id: string) => void;
  readonly onAsk: (id: string) => void;
  readonly onOpenInList: (id: string) => void;
}

export interface GraphContextMenuProps {
  readonly anchor: GraphMenuAnchor | null;
  readonly actions: GraphMenuActions;
  readonly onClose: () => void;
}

const DEPTHS = [1, 2, 3] as const;

function expandLabel(depth: (typeof DEPTHS)[number]): string {
  if (depth === 1) return t('inventory.menu.expand1', 'Expand 1 hop');
  if (depth === 2) return t('inventory.menu.expand2', 'Expand 2 hops');
  return t('inventory.menu.expand3', 'Expand 3 hops');
}

export function GraphContextMenu({ anchor, actions, onClose }: GraphContextMenuProps): React.JSX.Element {
  const act = (run: (id: string) => void) => () => {
    if (anchor !== null) run(anchor.id);
    onClose();
  };
  return (
    <Menu
      open={anchor !== null}
      onClose={onClose}
      anchorReference="anchorPosition"
      anchorPosition={anchor === null ? undefined : { top: anchor.y, left: anchor.x }}
      data-testid="inventory-graph-menu"
    >
      {DEPTHS.map((depth) => (
        <MenuItem
          key={depth}
          data-testid={`inventory-graph-menu-expand-${String(depth)}`}
          onClick={act((id) => {
            actions.onExpand(id, depth);
          })}
        >
          {expandLabel(depth)}
        </MenuItem>
      ))}
      <Divider />
      <MenuItem data-testid="inventory-graph-menu-hide" onClick={act(actions.onHide)}>
        {t('inventory.menu.hide', 'Hide node')}
      </MenuItem>
      <MenuItem data-testid="inventory-graph-menu-ask" onClick={act(actions.onAsk)}>
        {t('inventory.menu.ask', 'Ask about this')}
      </MenuItem>
      <MenuItem data-testid="inventory-graph-menu-list" onClick={act(actions.onOpenInList)}>
        {t('inventory.menu.openInList', 'Open in list')}
      </MenuItem>
    </Menu>
  );
}
