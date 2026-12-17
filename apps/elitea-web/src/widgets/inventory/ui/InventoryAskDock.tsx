/**
 * Where the Ask panel sits (#3972): docked beside the workspace on a wide
 * screen, and over it as a modal drawer below that, full screen on a phone.
 *
 * DOCKED, IT HAS A FIXED WIDTH, and the workspace gives up that width
 * (`ASK_DOCK_WIDTH`): a persistent drawer is drawn over the page, so a
 * resizable one would cover a strip of the canvas and the inspector that the
 * page cannot know to keep clear. `ResizableDrawer` reports no width to its
 * caller; resizing waits for one that does.
 *
 * DOCKED, IT DOES NOT CLOSE ON A CITATION. A citation clicked in a docked
 * panel selects and centres the entity on the canvas beside it, and the
 * conversation stays where it was; the modal form closes, because it covers
 * the canvas the citation points at.
 */
import Box from '@mui/material/Box';
import IconButton from '@mui/material/IconButton';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';
import CloseIcon from '@mui/icons-material/Close';

import type { InventoryTarget } from '@/entities/inventory';
import {
  InventoryAskPanel,
  InventoryAskSessions,
  useAskSessions,
  type InventoryAskController,
} from '@/features/inventory-chat';
import { t } from '@/shared/i18n';
import { ResizableDrawer } from '@/shared/ui/ResizableDrawer';

/** The docked panel's width, which the workspace keeps clear beside it. */
export const ASK_DOCK_WIDTH = '26.25rem';

const headerSx: SxProps<Theme> = (theme) => ({
  display: 'flex',
  alignItems: 'center',
  gap: 1,
  px: 2,
  py: 1,
  borderBottom: `1px solid ${theme.vars.palette.divider}`,
});
const titleSx: SxProps<Theme> = { flex: 1 };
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
  const title = t('inventory.ask.title', 'Ask this inventory');
  // Saved Ask conversations (issue 3973), listed only while the panel is open.
  const sessions = useAskSessions(target, ask, { enabled: open });
  const children = (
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
  );
  const content = (
    <>
      <Box sx={headerSx}>
        <Typography variant="headingSmall" sx={titleSx}>
          {title}
        </Typography>
        <IconButton size="small" aria-label={t('inventory.ask.close', 'Close Ask')} data-testid="inventory-ask-close" onClick={onClose}>
          <CloseIcon fontSize="small" />
        </IconButton>
      </Box>
      <Box sx={bodySx}>{children}</Box>
    </>
  );
  if (docked) {
    return (
      <ResizableDrawer
        open={open}
        onClose={onClose}
        width={ASK_DOCK_WIDTH}
        aria-label={title}
        data-testid="inventory-ask-drawer"
      >
        {content}
      </ResizableDrawer>
    );
  }
  return (
    <ResizableDrawer
      open={open}
      onClose={onClose}
      modal
      width={{ xs: '100%', sm: '75vw', md: '60vw' }}
      aria-label={title}
      data-testid="inventory-ask-drawer"
    >
      {content}
    </ResizableDrawer>
  );
}
