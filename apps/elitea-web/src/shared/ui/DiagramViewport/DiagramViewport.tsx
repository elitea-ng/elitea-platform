/**
 * A zoomable, pannable frame around a rendered diagram, with a fullscreen
 * view (issue 3987).
 *
 * It wraps ANY diagram as `children` — `MermaidDiagram` stays the render half
 * only — and imports nothing wiki-specific, so the chat answer renderer can
 * use it too.
 *
 *   [−] 100% [+] [fit] [⛶]
 *   ┌──────────────────────────┐
 *   │        (diagram)         │   Ctrl/⌘ + wheel zooms around the pointer,
 *   └──────────────────────────┘   drag pans once zoomed in; keys when focused.
 *
 * CSS TRANSFORM ONLY, NO DEPENDENCY. The legacy DeepWiki UI proved a hand
 * written transform is enough (zoom, Ctrl + scroll, a fullscreen modal), and
 * `svg-pan-zoom` would be a dependency bought for a toolbar. Zoom is not
 * animated, so reduced motion has nothing to turn off.
 *
 * FULLSCREEN renders the diagram a second time inside `BaseModal` (dialogs
 * only through `shared/ui`, ADR-0062), with the same toolbar; Esc closes it.
 */
import { useState } from 'react';

import AddIcon from '@mui/icons-material/Add';
import FitScreenIcon from '@mui/icons-material/FitScreen';
import FullscreenIcon from '@mui/icons-material/Fullscreen';
import FullscreenExitIcon from '@mui/icons-material/FullscreenExit';
import RemoveIcon from '@mui/icons-material/Remove';
import Box from '@mui/material/Box';
import IconButton from '@mui/material/IconButton';
import type { SxProps, Theme } from '@mui/material/styles';
import Tooltip from '@mui/material/Tooltip';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';

import { BaseModal } from '../BaseModal';
import { useDiagramViewport } from './useDiagramViewport';

/** @public shared/ui component API. */
export interface DiagramViewportProps {
  /** The rendered diagram. */
  readonly children: React.ReactNode;
  /** What the diagram is, for screen readers and the fullscreen title. Defaults to "Diagram". */
  readonly label?: string;
  readonly 'data-testid'?: string;
}

function frameSx(fullscreen: boolean): SxProps<Theme> {
  return (theme: Theme) => ({
    position: 'relative',
    borderWidth: '0.0625rem',
    borderStyle: 'solid',
    borderColor: theme.vars.palette.role.border,
    borderRadius: theme.vars.shape.radiusSm,
    // The fullscreen copy fills the dialog, its surface taking what the toolbar leaves.
    ...(fullscreen ? { height: '100%', display: 'flex', flexDirection: 'column' } : {}),
  });
}
const toolbarSx: SxProps<Theme> = (theme: Theme) => ({
  display: 'flex',
  alignItems: 'center',
  justifyContent: 'flex-end',
  gap: 0.5,
  paddingX: 1,
  paddingY: 0.5,
  borderBottomWidth: '0.0625rem',
  borderBottomStyle: 'solid',
  borderBottomColor: theme.vars.palette.role.border,
  color: theme.vars.palette.role.textMuted,
});
const percentSx: SxProps<Theme> = { minWidth: '3rem', textAlign: 'center', color: 'role.textMuted' };
/** The surface: a grab cursor once there is something to drag. */
function viewportSx(fullscreen: boolean, scale: number, dragging: boolean): SxProps<Theme> {
  return (theme: Theme) => ({
    position: 'relative',
    overflow: 'hidden',
    '&:focus-visible': { outline: `0.125rem solid ${theme.vars.palette.focus.ring}`, outlineOffset: '-0.125rem' },
    ...(fullscreen ? { flex: 1, minHeight: 0 } : {}),
    // Zoomed in, a touch drag pans the diagram instead of scrolling the page.
    ...(scale > 1 ? { cursor: dragging ? 'grabbing' : 'grab', touchAction: 'none' } : {}),
  });
}

// The padding is the content's, so an unzoomed diagram measures exactly the viewport and fits at 1×.
const contentSx: SxProps<Theme> = { transformOrigin: '0 0', padding: 1 };

interface FrameProps {
  readonly children: React.ReactNode;
  readonly label: string;
  readonly fullscreen: boolean;
  readonly onToggleFullscreen: () => void;
  readonly testId: string | undefined;
}

function ToolButton({
  label,
  onClick,
  children,
  testId,
}: {
  readonly label: string;
  readonly onClick: () => void;
  readonly children: React.ReactNode;
  readonly testId: string;
}): React.JSX.Element {
  return (
    <Tooltip title={label}>
      <IconButton size="small" aria-label={label} onClick={onClick} data-testid={testId}>
        {children}
      </IconButton>
    </Tooltip>
  );
}

function ViewportFrame({ children, label, fullscreen, onToggleFullscreen, testId }: FrameProps): React.JSX.Element {
  // The fullscreen copy fits the diagram to its window, which is much larger than the frame in the page.
  const viewport = useDiagramViewport(onToggleFullscreen, fullscreen);
  const { view } = viewport;
  const fullscreenLabel = fullscreen
    ? t('shared.ui.diagramViewport.exitFullscreen', 'Exit fullscreen')
    : t('shared.ui.diagramViewport.fullscreen', 'Fullscreen (F)');
  return (
    <Box sx={frameSx(fullscreen)} data-testid={testId} data-scale={view.scale.toFixed(2)}>
      <Box sx={toolbarSx} role="toolbar" aria-label={t('shared.ui.diagramViewport.toolbar', 'Diagram controls')}>
        <ToolButton label={t('shared.ui.diagramViewport.zoomOut', 'Zoom out (−)')} onClick={viewport.zoomOut} testId="diagram-zoom-out">
          <RemoveIcon fontSize="small" />
        </ToolButton>
        <Typography variant="labelSmall" sx={percentSx} aria-live="polite" data-testid="diagram-zoom-level">
          {`${String(Math.round(view.scale * 100))}%`}
        </Typography>
        <ToolButton label={t('shared.ui.diagramViewport.zoomIn', 'Zoom in (+)')} onClick={viewport.zoomIn} testId="diagram-zoom-in">
          <AddIcon fontSize="small" />
        </ToolButton>
        <ToolButton label={t('shared.ui.diagramViewport.fit', 'Fit (0)')} onClick={viewport.fit} testId="diagram-fit">
          <FitScreenIcon fontSize="small" />
        </ToolButton>
        <ToolButton label={fullscreenLabel} onClick={onToggleFullscreen} testId="diagram-fullscreen">
          {fullscreen ? <FullscreenExitIcon fontSize="small" /> : <FullscreenIcon fontSize="small" />}
        </ToolButton>
      </Box>
      <Box
        ref={viewport.viewportRef}
        // A focusable pan/zoom surface that takes its own keys: an application, not a document.
        role="application"
        aria-roledescription={t('shared.ui.diagramViewport.roleDescription', 'zoomable diagram')}
        aria-label={label}
        tabIndex={0}
        onKeyDown={viewport.onKeyDown}
        onPointerDown={viewport.onPointerDown}
        onPointerMove={viewport.onPointerMove}
        onPointerUp={viewport.onPointerUp}
        onPointerCancel={viewport.onPointerUp}
        sx={viewportSx(fullscreen, view.scale, viewport.dragging)}
        data-testid="diagram-viewport"
      >
        <Box
          ref={viewport.contentRef}
          sx={contentSx}
          data-testid="diagram-content"
          style={{ transform: `translate(${String(view.x)}px, ${String(view.y)}px) scale(${String(view.scale)})` }}
        >
          {children}
        </Box>
      </Box>
    </Box>
  );
}

export function DiagramViewport({ children, label, 'data-testid': dataTestId }: DiagramViewportProps): React.JSX.Element {
  const [fullscreen, setFullscreen] = useState(false);
  const title = label ?? t('shared.ui.diagramViewport.label', 'Diagram');
  return (
    <>
      <ViewportFrame
        label={title}
        fullscreen={false}
        onToggleFullscreen={() => {
          setFullscreen(true);
        }}
        testId={dataTestId}
      >
        {children}
      </ViewportFrame>
      <BaseModal
        open={fullscreen}
        onClose={() => {
          setFullscreen(false);
        }}
        variant="complex"
        fullscreen
        title={title}
        data-testid="diagram-fullscreen-dialog"
        content={
          fullscreen ? (
            <ViewportFrame
              label={title}
              fullscreen
              onToggleFullscreen={() => {
                setFullscreen(false);
              }}
              testId="diagram-viewport-fullscreen"
            >
              {children}
            </ViewportFrame>
          ) : null
        }
      />
    </>
  );
}
