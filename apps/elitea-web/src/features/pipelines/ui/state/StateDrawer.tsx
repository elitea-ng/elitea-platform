/**
 * Ported from `apps/elitea-ui/src/[fsd]/features/pipelines/flow-editor/ui/
 * state/StateDrawer.jsx` (215 lines) — unit A2j. The flow editor's
 * right-hand State drawer: header + `StateVariableList` body, resizable via
 * the already-landed A2d `useResizableDrawer` hook, with the
 * add/update/delete/toggle state-mutation handlers that drive
 * `yamlJsonObject.state`.
 *
 * `CloseIcon` (baseline: `@/components/Icons/CloseIcon`, a custom SVG) ->
 * `@mui/icons-material/Close`, the same already-established substitute
 * `shared/ui/BaseModal.tsx`/`shared/ui/ExpandedViewerModal.tsx` use for the
 * identical gap. `IconButton` `variant="elitea"` is dropped, same reasoning
 * as `./StateVariableIconButton.tsx`. All `borderRadius`/ad-hoc-`fontSize`
 * concerns from the baseline's own `stateDrawerStyles` do not apply here —
 * this file has neither.
 */
import type { ReactNode } from 'react';
import { useCallback, useEffect, useMemo } from 'react';

import CloseIcon from '@mui/icons-material/Close';
import Box from '@mui/material/Box';
import IconButton from '@mui/material/IconButton';
import type { SxProps, Theme } from '@mui/material/styles';
import Typography from '@mui/material/Typography';

import { FlowEditorConstants } from '../../lib/flow-editor/constants';
import { getDefaultValueForType } from '../../lib/flow-editor/helpers/state.helpers';
import { useResizableDrawer } from '../../lib/flow-editor/hooks/useResizableDrawer';
import { patchStateVariableMap, stateVariableSpecsForDisplay } from '../../lib/stateVariableSpec.helpers';
import type { SetYamlJsonObject } from '../../lib/flow-editor/reactFlowTypes';
import type { YamlPipelineDocument } from '../../lib/flow-editor/helpers/pipelineFlow.types';
import { ClipboardIcon } from '@/shared/ui/icons/clipboard-icon';
import { t } from '@/shared/i18n';

import { StateVariableList } from './StateVariableList';

/** @public */
export interface StateDrawerProps {
  readonly isOpen: boolean;
  readonly onClose: () => void;
  readonly setYamlJsonObject: SetYamlJsonObject;
  readonly yamlJsonObject: YamlPipelineDocument;
  readonly disabled?: boolean | undefined;
  /** Horizontal offset in pixels from the right edge (e.g. `400` when `NodeConfigDrawer` is open). */
  readonly rightOffset?: number | undefined;
  /** Reports the active drawer width in pixels while open (`0` when closed) so canvas overlays (minimap) dock beside it without overlap. */
  readonly onWidthChange?: ((width: number) => void) | undefined;
}

type StateMap = Readonly<Record<string, unknown>>;

function stateOf(document: YamlPipelineDocument): StateMap {
  return document.state ?? {};
}

export function StateDrawer(props: StateDrawerProps): ReactNode {
  const { isOpen, onClose, setYamlJsonObject, yamlJsonObject, disabled, rightOffset = 0, onWidthChange } = props;
  const displayStates = useMemo(
    () => (yamlJsonObject.state === undefined ? undefined : stateVariableSpecsForDisplay(stateOf(yamlJsonObject))),
    [yamlJsonObject],
  );

  const { containerRef, drawerWidth, isResizing, isHoveringHandle, setIsHoveringHandle, handleResizeStart } =
    useResizableDrawer();

  useEffect(() => {
    onWidthChange?.(isOpen ? drawerWidth : 0);
  }, [isOpen, drawerWidth, onWidthChange]);

  const handleToggleState = useCallback(
    (name: string, enabled: boolean) => {
      const oldState = yamlJsonObject.state ? stateOf(yamlJsonObject) : { ...FlowEditorConstants.DefaultState };
      let newState: Record<string, unknown>;
      if (enabled) {
        newState = {
          ...oldState,
          [name]: {
            type: FlowEditorConstants.DefaultStateTypes[name] ?? FlowEditorConstants.StateVariableTypes.String,
          },
        };
      } else {
        newState = { ...oldState };
        delete newState[name];
      }
      setYamlJsonObject({ ...yamlJsonObject, state: newState } as YamlPipelineDocument);
    },
    [setYamlJsonObject, yamlJsonObject],
  );

  const handleUpdateState = useCallback(
    (name: string, changes: Readonly<Record<string, unknown>>) => {
      const updated = patchStateVariableMap(stateOf(yamlJsonObject), name, changes);
      const document = { ...yamlJsonObject, state: updated.state } as YamlPipelineDocument;
      setYamlJsonObject(document, updated.stateRename ? { stateRename: updated.stateRename } : undefined);
    },
    [setYamlJsonObject, yamlJsonObject],
  );

  const handleDeleteState = useCallback(
    (name: string) => {
      const newState = { ...stateOf(yamlJsonObject) };
      delete newState[name];
      setYamlJsonObject({ ...yamlJsonObject, state: newState } as YamlPipelineDocument);
    },
    [setYamlJsonObject, yamlJsonObject],
  );

  const handleAddState = useCallback(
    (name: string, type = 'str'): boolean => {
      if (!name) return false;
      const currentState = yamlJsonObject.state ? stateOf(yamlJsonObject) : undefined;
      if (currentState && Object.hasOwn(currentState, name)) return false;
      if (!/^[a-zA-Z][a-zA-Z0-9_]*$/.test(name)) return false;
      const updated: Record<string, unknown> = {
        ...(currentState ?? FlowEditorConstants.DefaultState),
      };
      updated[name] = { type, value: getDefaultValueForType(type) };
      setYamlJsonObject({ ...yamlJsonObject, state: updated } as YamlPipelineDocument);
      return true;
    },
    [setYamlJsonObject, yamlJsonObject],
  );

  if (!isOpen) return null;

  return (
    <Box
      ref={containerRef}
      sx={containerSx(drawerWidth, isResizing, isHoveringHandle, rightOffset)}
      data-testid="pipeline-state-drawer"
    >
      <Box
        sx={resizeHandleSx}
        onMouseDown={handleResizeStart}
        onMouseEnter={() => setIsHoveringHandle(true)}
        onMouseLeave={() => setIsHoveringHandle(false)}
      />
      <Box sx={headerSx}>
        <Box sx={headerContentSx}>
          <Box sx={headerIconSx}>
            <ClipboardIcon />
          </Box>
          <Typography variant="labelSmall" sx={headerTitleSx}>
            {t('pipelines.flowEditor.state.drawerTitle', 'STATE')}
          </Typography>
        </Box>
        <IconButton
          aria-label={t('pipelines.flowEditor.state.closeDrawer', 'Close')}
          onClick={onClose}
          sx={closeButtonSx}
          data-testid="pipeline-state-drawer-close-button"
        >
          <CloseIcon fontSize="small" />
        </IconButton>
      </Box>
      <Box sx={contentSx}>
        <StateVariableList
          states={displayStates}
          drawerWidth={drawerWidth}
          onUpdateState={handleUpdateState}
          onDeleteState={handleDeleteState}
          onToggleState={handleToggleState}
          onAddState={handleAddState}
          disabled={disabled}
        />
      </Box>
    </Box>
  );
}

function containerSx(width: number, isResizing: boolean, isHovering: boolean, rightOffset: number): SxProps<Theme> {
  return (theme: Theme) => ({
    position: 'absolute',
    top: 0,
    right: `${rightOffset / 16}rem`,
    width: `${width}px`,
    height: '100%',
    display: 'flex',
    flexDirection: 'column',
    borderLeft: `.0625rem solid ${
      isResizing ? theme.vars.palette.role.primaryPressed : isHovering ? theme.vars.palette.border.flowNode : theme.vars.palette.role.border
    }`,
    background: theme.vars.palette.background.secondary,
    zIndex: 10,
    transition: isResizing ? 'none' : 'border-color 0.2s ease, right 0.2s ease',
  });
}

const resizeHandleSx: SxProps<Theme> = {
  position: 'absolute',
  left: '-0.25rem',
  top: 0,
  width: '.5rem',
  height: '100%',
  cursor: 'ew-resize',
  zIndex: 11,
};

const headerSx: SxProps<Theme> = (theme: Theme) => ({
  height: theme.spacing(5.5),
  padding: `${theme.spacing(1)} ${theme.spacing(1.5)} ${theme.spacing(1)} ${theme.spacing(2)}`,
  width: '100%',
  borderBottom: `.0625rem solid ${theme.vars.palette.role.border}`,
  display: 'flex',
  alignItems: 'center',
  justifyContent: 'space-between',
});

const headerContentSx: SxProps<Theme> = (theme: Theme) => ({
  display: 'flex',
  alignItems: 'center',
  gap: theme.spacing(0.8),
});

const headerIconSx: SxProps<Theme> = (theme: Theme) => ({
  display: 'flex',
  alignItems: 'center',
  color: theme.vars.palette.icon.fill.secondary,
});

const headerTitleSx: SxProps<Theme> = (theme: Theme) => ({
  textTransform: 'uppercase',
  letterSpacing: '0.06em',
  color: theme.vars.palette.role.textMuted,
});

const closeButtonSx: SxProps<Theme> = (theme: Theme) => ({
  marginLeft: 0,
  padding: theme.spacing(1),
  color: theme.vars.palette.icon.fill.default,
});

const contentSx: SxProps<Theme> = (theme: Theme) => ({
  overflow: 'auto',
  display: 'flex',
  flexDirection: 'column',
  paddingInline: theme.spacing(2),
  paddingTop: theme.spacing(2),
  paddingBottom: theme.spacing(2),
  boxSizing: 'border-box',
  width: '100%',
  flex: 1,
  gap: theme.spacing(2),
});
