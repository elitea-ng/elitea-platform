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
 * editor uses: after ABOUT ONE SECOND WITHOUT A KEY (so the form is dirty, and
 * its unsaved-changes guard and any autosave see the edit, while the dialog is
 * still open), and at once when it closes (Escape, the close button, a click
 * outside) or unmounts. Closing is a commit, never a discard, and the same text
 * is never handed over twice. While it is open the page behind it is inert, so
 * nothing else can change the value. It used to call `onChange` on every pause
 * of 30 ms, and each call re-rendered the whole agent editor behind the dialog:
 * measured in a webkit CI run, typing 21 characters took 9 s (about 430 ms a
 * key), which is what pushed the full-screen journey (J14c) past its 30 s test
 * timeout. Keystrokes now cost the page at most one update per idle second.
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

/** Idle time after the last key before the draft is handed to the form (so it becomes dirty without the dialog closing). */
export const FULLSCREEN_IDLE_COMMIT_MS = 1000;

export function InstructionsFullscreenButton({ value, onChange, disabled }: InstructionsFullscreenButtonProps): ReactNode {
  const [open, setOpen] = useState(false);
  const [draft, setDraft] = useState(value);
  const editorRef = useRef<CodeMirrorEditorHandle>(null);
  // The text the form was last given while the dialog is open: nothing is handed over twice.
  const committed = useRef(value);
  // What an unmount while the dialog is open still has to hand over (a route change, Back, an agent switch).
  const pending = useRef({ open, draft, onChange });
  pending.current = { open, draft, onChange };

  const commit = (text: string): void => {
    if (text === committed.current) return;
    committed.current = text;
    pending.current.onChange(text);
  };

  // A longer pause hands the draft over too, so the form is dirty (unsaved-changes guard, autosave) while
  // the dialog is still open; rapid typing causes one call, not one per key.
  useEffect(() => {
    if (!open) return undefined;
    const timer = setTimeout(() => commit(draft), FULLSCREEN_IDLE_COMMIT_MS);
    return () => clearTimeout(timer);
    // eslint-disable-next-line react-hooks/exhaustive-deps -- `commit` only reads refs
  }, [open, draft]);

  useEffect(
    () => () => {
      const { open: wasOpen, draft: last } = pending.current;
      if (wasOpen) commit(last);
    },
    // eslint-disable-next-line react-hooks/exhaustive-deps -- runs on unmount only; `commit` only reads refs
    [],
  );

  const openDialog = (): void => {
    setDraft(value);
    committed.current = value;
    setOpen(true);
  };
  const closeDialog = (): void => {
    // Read from the editor, not the debounced `draft`: a key pressed just
    // before Escape has not reached the state yet.
    commit(editorRef.current?.getCode() ?? draft);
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
