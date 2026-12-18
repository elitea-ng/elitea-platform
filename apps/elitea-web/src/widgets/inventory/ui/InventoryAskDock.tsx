/**
 * Where the Ask panel sits (#3972): docked beside the workspace on a wide
 * screen, and over it as a modal drawer below that, full screen on a phone.
 * The shell is the shared `ChatDock` (lifted from here for the DeepWiki chat,
 * #3990).
 *
 * DOCKED, IT HAS A FIXED WIDTH, and the workspace gives up that width
 * (`ASK_DOCK_WIDTH`).
 *
 * DOCKED, IT DOES NOT CLOSE ON A CITATION. A citation clicked in a docked
 * panel selects and centres the entity on the canvas beside it, and the
 * conversation stays where it was; the modal form closes, because it covers
 * the canvas the citation points at.
 */
import Box from '@mui/material/Box';
import type { SxProps, Theme } from '@mui/material/styles';

import type { InventoryTarget } from '@/entities/inventory';
import {
  InventoryAskPanel,
  InventoryAskSessions,
  useAskSessions,
  type InventoryAskController,
} from '@/features/inventory-chat';
import { t } from '@/shared/i18n';
import { ChatDock } from '@/shared/ui/ChatDock';

/** The docked panel's width, which the workspace keeps clear beside it. */
export const ASK_DOCK_WIDTH = '26.25rem';

const bodySx: SxProps<Theme> = { flex: 1, minHeight: 0, p: 2 };

export interface InventoryAskDockProps {
  readonly target: InventoryTarget;
  readonly ask: InventoryAskController;
  readonly open: boolean;
  /** Beside the page (a wide screen) or over it. */
  readonly docked: boolean;
  readonly onClose: () => void;
  readonly modelPicker: React.ReactNode;
  /** A question to put in the composer ("Ask about this"). */
  readonly prefill: { readonly text: string; readonly nonce: number } | undefined;
  /** A citation clicked: the workspace selects the entity where the user is looking. */
  readonly onOpenEntity: (entityId: string) => void;
}

export function InventoryAskDock({
  target,
  ask,
  open,
  docked,
  onClose,
  modelPicker,
  prefill,
  onOpenEntity,
}: InventoryAskDockProps): React.JSX.Element {
  // Saved Ask conversations (issue 3973), listed only while the panel is open.
  const sessions = useAskSessions(target, ask, { enabled: open });
  return (
    <ChatDock
      open={open}
      onClose={onClose}
      docked={docked}
      title={t('inventory.ask.title', 'Ask this inventory')}
      dockedWidth={ASK_DOCK_WIDTH}
      closeLabel={t('inventory.ask.close', 'Close Ask')}
      closeTestId="inventory-ask-close"
      data-testid="inventory-ask-drawer"
    >
      <Box sx={bodySx}>
        <InventoryAskPanel
          turns={ask.turns}
          pendingQuestion={ask.pendingQuestion}
          progress={{ steps: ask.steps, answer: ask.streamingAnswer }}
          error={ask.error}
          onAsk={ask.ask}
          onStop={ask.stop}
          onClear={ask.clear}
          {...(sessions.conversations.length > 0 ? { sessions: <InventoryAskSessions sessions={sessions} /> } : {})}
          modelPicker={modelPicker}
          prefill={prefill}
          // The panel resolved the cited name to an id first, so the selection is
          // an id like a list click's: neighbours and the row highlight key on it.
          resolveEntity={ask.resolveEntity}
          onOpenEntity={(entityId) => {
            if (!docked) onClose();
            onOpenEntity(entityId);
          }}
        />
      </Box>
    </ChatDock>
  );
}
