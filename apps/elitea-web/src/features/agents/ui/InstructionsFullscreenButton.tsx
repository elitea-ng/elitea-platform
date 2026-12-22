import { useEffect, useRef, useState, type ReactNode } from 'react';

import OpenInFullOutlinedIcon from '@mui/icons-material/OpenInFullOutlined';
import Box from '@mui/material/Box';
import IconButton from '@mui/material/IconButton';
import Tooltip from '@mui/material/Tooltip';
import type { SxProps, Theme } from '@mui/material/styles';

import { t } from '@/shared/i18n';
import { BaseModal } from '@/shared/ui/BaseModal';
import { CodeMirrorEditor, type CodeMirrorEditorHandle } from '@/shared/ui/CodeMirrorEditor';

/**
 * Opens the Instructions field on a near-fullscreen surface.
 *
 * The reference gives every long-text agent field an expand affordance
 * (`[fsd]/shared/ui/input/StyledInputEnhancer.jsx`'s `showFullScreenButton`,
 * and the fullscreen dialog behind it). This app had none, so an agent's
 * instructions — the longest field on the page — could only ever be edited
 * inside an 8rem editor box, and the legacy suite's fullscreen cases
 * (`agents/test_agent_character_limits.py`) had nothing to open.
 *
 * A separate file, not eight more lines inside `InstructionsInput.tsx`: that
 * file is at 393 of its 400-line §3.5 budget.
 *
 * The dialog edits a DRAFT and hands it to the same `onChange` the inline
 * editor uses when it closes (Escape, the close button, a click outside), so
 * closing is a commit, never a discard. While it is open the page behind it is
 * inert, so nothing else can change the value and the draft has no second copy
 * to reconcile. It used to call `onChange` on every pause in typing, and each
 * call re-rendered the whole agent editor behind the dialog: measured in a
 * webkit CI run, typing 21 characters took 9 s (about 430 ms a key), which is
 * what pushed the full-screen journey (J14c) past its 30 s test timeout.
 * Keeping the keystrokes inside the dialog costs the page one update, at close.
 *
 * The mention pickers ("/" tools, "~" skills) are deliberately NOT wired into
 * the fullscreen editor. They are driven by CodeMirror extensions bound to the
 * inline editor's own view (`InstructionsInput.tsx`'s bridge), and a second
 * view would need a second set of hook instances writing to one value. The
 * dialog is for reading and writing long text; the pickers stay where they
 * work.
 */
export interface InstructionsFullscreenButtonProps {
  readonly value: string;
  readonly onChange: (value: string) => void;
  readonly disabled?: boolean | undefined;
}

export function InstructionsFullscreenButton({ value, onChange, disabled }: InstructionsFullscreenButtonProps): ReactNode {
  const [open, setOpen] = useState(false);
  const [draft, setDraft] = useState(value);
  const editorRef = useRef<CodeMirrorEditorHandle>(null);
  // What an unmount while the dialog is open still has to hand over (a route change, Back, an agent switch).
  const pending = useRef({ open, draft, value, onChange });
  pending.current = { open, draft, value, onChange };
  useEffect(
    () => () => {
      const { open: wasOpen, draft: last, value: shown, onChange: commit } = pending.current;
      if (wasOpen && last !== shown) commit(last);
    },
    [],
  );

  const openDialog = (): void => {
    setDraft(value);
    setOpen(true);
  };
  const closeDialog = (): void => {
    // Read from the editor, not the debounced `draft`: a key pressed just
    // before Escape has not reached `onChange` yet.
    const latest = editorRef.current?.getCode() ?? draft;
    if (latest !== value) onChange(latest);
    pending.current.open = false;
    setOpen(false);
  };

  return (
    <Box sx={wrapperSx}>
      <Tooltip title={t('features.agents.instructionsFullscreen.open', 'Open in full screen')}>
        <IconButton
          size="small"
          aria-label={t('features.agents.instructionsFullscreen.open', 'Open in full screen')}
          data-testid="agent-instructions-fullscreen-button"
          onClick={openDialog}
        >
          <OpenInFullOutlinedIcon fontSize="small" />
        </IconButton>
      </Tooltip>
      <BaseModal
        open={open}
        variant="complex"
        fullscreen
        onClose={closeDialog}
        title={t('features.agents.instructionsFullscreen.title', 'Instructions')}
        data-testid="agent-instructions-fullscreen-dialog"
        content={
          <CodeMirrorEditor
            ref={editorRef}
            value={draft}
            onChange={setDraft}
            readOnly={disabled}
            minHeight="60vh"
            aria-label={t('features.agents.instructionsFullscreen.editorAriaLabel', 'Instructions, full screen')}
          />
        }
      />
    </Box>
  );
}

const wrapperSx: SxProps<Theme> = { display: 'flex', justifyContent: 'flex-end' };
