/**
 * The button that opens the console assistant's panel, and the panel itself,
 * loaded when it is first opened so the console's first load does not carry
 * it. Mounted by `AdminLayout` for a person whose document holds an area
 * (ADR-0064 section 4); the server decides the rest, on the opening.
 */
import { lazy, Suspense, useEffect, useRef, useState, type ReactNode } from 'react';

import { useRouter } from '@tanstack/react-router';

import SmartToyOutlinedIcon from '@mui/icons-material/SmartToyOutlined';
import IconButton from '@mui/material/IconButton';
import Tooltip from '@mui/material/Tooltip';

import { t } from '@/shared/i18n';

import { takePanelReturn } from './useAssistantPanel';

const AdminAssistantPanel = lazy(() => import('./AdminAssistantPanel').then((loaded) => ({ default: loaded.AdminAssistantPanel })));

/**
 * The button shows while the document says the assistant is available. A panel
 * that is open stays open when a later read says otherwise: the server ends it,
 * and the panel then says why.
 *
 * The button of the frame and the panel it opens, a sibling of the page in the frame's row. */
export function AdminAssistantLauncher({ available }: { readonly available: boolean }): ReactNode {
  const router = useRouter();
  const [open, setOpen] = useState(false);
  const button = useRef<HTMLButtonElement>(null);
  const opened = useRef(false);
  // Back from the sign-in the panel asked for: it opens again, once.
  useEffect(() => {
    if (takePanelReturn(window.location.pathname + window.location.search)) setOpen(true);
  }, []);
  // The focus goes back to the button when the panel closes.
  useEffect(() => {
    if (open) opened.current = true;
    else if (opened.current) button.current?.focus();
  }, [open]);
  const label = t('pages.admin.assistant.open', 'Open the console assistant');
  return (
    <>
      {open || !available ? null : (
        <Tooltip title={label}>
          <IconButton
            ref={button}
            aria-label={label}
            aria-expanded={open}
            onClick={() => setOpen(true)}
            data-testid="assistant-open"
            sx={{ position: 'fixed', insetBlockEnd: 16, insetInlineEnd: 16, zIndex: (theme) => theme.zIndex.appBar }}
          >
            <SmartToyOutlinedIcon />
          </IconButton>
        </Tooltip>
      )}
      {open ? (
        <Suspense fallback={null}>
          <AdminAssistantPanel onClose={() => setOpen(false)} onNavigate={(path) => router.history.push(path)} />
        </Suspense>
      ) : null}
    </>
  );
}
