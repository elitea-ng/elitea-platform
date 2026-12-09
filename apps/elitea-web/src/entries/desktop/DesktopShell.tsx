import { Alert, Box, Button, CircularProgress, Dialog, DialogActions, DialogContent, DialogTitle, Stack, TextField, Typography } from '@mui/material';
import { useEffect, useRef, useState, type ReactNode } from 'react';

import type { AppIpc } from '@/shared/desktop/appEvents';
import { needsAttention, type DoctorIpc } from '@/shared/desktop/doctorIpc';
import type { HostBridge, HostDeployment, HostState } from '@/shared/desktop/hostBridge';
import { t } from '@/shared/i18n';
import { BrandLogoFull } from '@/shared/ui/brand-logo';
import { DoctorPanel, useActivityFeed } from '@/widgets/desktop-shell';

import { launchApp } from './launchApp';
import { SendReportHost } from './SendReportHost';
import { productName } from '@/shared/brand';

const HEADING = { fontWeight: 600, fontSize: '1.0625rem', textAlign: 'center' } as const;

type Phase =
  | { kind: 'loading' }
  | { kind: 'no-host' }
  | { kind: 'connect'; error?: string }
  | { kind: 'confirm'; deployment: HostDeployment; error?: string }
  | { kind: 'signing-in'; deployment: HostDeployment }
  | { kind: 'app'; state: HostState };

function describe(error: unknown): string {
  if (typeof error === 'string') return error;
  return error instanceof Error ? error.message : 'Something went wrong.';
}

type Launch = typeof launchApp;

/** Mounts the real app into its own container; the shell's screens stay out of its tree. */
function AppHost({ bridge, state, launch }: { bridge: HostBridge; state: HostState; launch: Launch }) {
  const ref = useRef<HTMLDivElement>(null);
  const [problem, setProblem] = useState<string | undefined>();
  useEffect(() => {
    const container = ref.current;
    if (container === null) return undefined;
    // Signed out (refresh failed, or the device was revoked): the host has
    // already dropped the session. A reload is the thorough reset — it clears
    // every in-memory store and lands on the connect screen.
    const reboot = (): void => {
      useActivityFeed.getState().reset();
      window.location.reload();
    };
    const launched = launch({
      bridge,
      state,
      container,
      onSignedOut: reboot,
      onUpgradeRequired: () => setProblem(`This version of ${productName()} is older than your deployment allows. Update the app to continue.`),
    });
    launched.catch((error: unknown) => setProblem(describe(error)));
    return () => {
      void launched.then((root) => root.unmount()).catch(() => undefined);
    };
  }, [bridge, state, launch]);
  return (
    <>
      {problem !== undefined && <Alert severity="warning">{problem}</Alert>}
      <div ref={ref} />
    </>
  );
}

export interface DesktopShellProps {
  bridge: HostBridge | undefined;
  /** The host's Doctor; without it there is no diagnostics notice or dialog. */
  doctor?: DoctorIpc | undefined;
  /** `app://command`, for Help › Run Diagnostics… and `signed_out` (listened to live; `ready` is the app's). */
  appIpc?: AppIpc | undefined;
  /** The host ended the session on this computer while the app ran (`signed_out`); default: reload to the connect screen. */
  onSignedOut?: (() => void) | undefined;
  /** Starts the signed-in app (tests pass a stand-in). */
  launch?: Launch | undefined;
}

/**
 * The launch notice and the Help › Run Diagnostics… dialog, over every
 * screen: signed in or not (a sign-in the stored file blocks is exactly
 * when it is needed).
 */
function useDiagnostics(doctor: DoctorIpc | undefined, appIpc: AppIpc | undefined) {
  const [open, setOpen] = useState(false);
  const [attention, setAttention] = useState(false);
  useEffect(() => {
    if (doctor === undefined) return;
    // This computer's files only: no network before the person chose a deployment.
    doctor
      .run('local')
      .then((checks) => setAttention(needsAttention(checks)))
      .catch(() => undefined);
  }, [doctor]);
  useEffect(() => {
    if (appIpc === undefined || doctor === undefined) return undefined;
    let off: (() => void) | undefined;
    let disposed = false;
    appIpc
      .onCommand((command) => {
        if (command.id === 'run_diagnostics') setOpen(true);
      })
      .then((unsubscribe) => {
        if (disposed) unsubscribe();
        else off = unsubscribe;
      })
      .catch(() => undefined);
    return () => {
      disposed = true;
      off?.();
    };
  }, [appIpc, doctor]);
  const show = (): void => {
    setAttention(false);
    setOpen(true);
  };
  const element =
    doctor === undefined ? null : (
      <>
        {attention && (
          <Alert
            severity="warning"
            sx={{ position: 'fixed', right: 16, bottom: 16, zIndex: (theme) => theme.zIndex.snackbar, maxWidth: 420 }}
            action={<Button onClick={show}>{t('desktop.doctor.run', 'Run Diagnostics')}</Button>}
            onClose={() => setAttention(false)}
          >
            {t('desktop.doctor.attention', 'Something needs attention.')}
          </Alert>
        )}
        <Dialog open={open} onClose={() => setOpen(false)} fullWidth maxWidth="sm" aria-labelledby="doctor-title">
          <DialogTitle id="doctor-title">{t('desktop.doctor.title', 'Diagnostics')}</DialogTitle>
          <DialogContent>{open && <DoctorPanel ipc={doctor} />}</DialogContent>
          <DialogActions>
            <Button onClick={() => setOpen(false)}>{t('desktop.doctor.close', 'Close')}</Button>
          </DialogActions>
        </Dialog>
      </>
    );
  return { element, show: doctor === undefined ? undefined : show };
}

/**
 * The host's `signed_out` (the Doctor moved the stored sign-in aside): the
 * host already forgot the session, so a signed-in app reloads — the same
 * thorough reset as a sign-out — and lands on the connect screen.
 */
function useHostSignOut(appIpc: AppIpc | undefined, active: boolean, onSignedOut: () => void): void {
  useEffect(() => {
    if (appIpc === undefined || !active) return undefined;
    let off: (() => void) | undefined;
    let disposed = false;
    appIpc
      .onCommand((command) => {
        if (command.id === 'signed_out') onSignedOut();
      })
      .then((unsubscribe) => {
        if (disposed) unsubscribe();
        else off = unsubscribe;
      })
      .catch(() => undefined);
    return () => {
      disposed = true;
      off?.();
    };
  }, [appIpc, active, onSignedOut]);
}

const reloadPage = (): void => window.location.reload();

export function DesktopShell({ bridge, doctor, appIpc, onSignedOut = reloadPage, launch = launchApp }: DesktopShellProps) {
  const diagnostics = useDiagnostics(doctor, appIpc);
  const [signedIn, setSignedIn] = useState(false);
  useHostSignOut(appIpc, signedIn, onSignedOut);
  const shell = <ShellScreens bridge={bridge} onDiagnose={diagnostics.show} onAppShown={setSignedIn} launch={launch} />;
  return (
    <>
      {shell}
      {diagnostics.element}
      {/* "Send report" (ADR-0058 E9.4b): here, beside the app, so it opens from the app's error screen too. */}
      {signedIn && <SendReportHost />}
    </>
  );
}

/** An error, with the way to the Doctor (a stored file can be what blocks sign-in). */
function ErrorAlert({ text, onDiagnose }: { text: string; onDiagnose: (() => void) | undefined }) {
  return (
    <Alert
      severity="error"
      action={onDiagnose === undefined ? undefined : <Button color="inherit" size="small" onClick={onDiagnose}>{t('desktop.doctor.run', 'Run Diagnostics')}</Button>}
    >
      {text}
    </Alert>
  );
}

interface ShellScreensProps {
  bridge: HostBridge | undefined;
  onDiagnose: (() => void) | undefined;
  /** Whether the signed-in app is the screen now. */
  onAppShown: (shown: boolean) => void;
  launch: Launch;
}

function ShellScreens({ bridge, onDiagnose, onAppShown, launch }: ShellScreensProps) {
  const [phase, setPhase] = useState<Phase>(bridge === undefined ? { kind: 'no-host' } : { kind: 'loading' });
  const appShown = phase.kind === 'app';
  useEffect(() => onAppShown(appShown), [appShown, onAppShown]);
  const [url, setUrl] = useState('');
  /** The attempt the person cancelled: its rejection is not an error to show. */
  const cancelled = useRef(false);

  useEffect(() => {
    if (bridge === undefined) return;
    bridge
      .state()
      .then((state) => {
        if (state.signedIn && state.origin !== null) setPhase({ kind: 'app', state });
        else {
          if (state.origin !== null) setUrl(state.origin);
          setPhase({ kind: 'connect' });
        }
      })
      .catch((error: unknown) => setPhase({ kind: 'connect', error: describe(error) }));
  }, [bridge]);

  if (bridge === undefined || phase.kind === 'no-host') {
    return <Centered><Alert severity="info">Open {productName()} from the desktop app. This page needs the app's host.</Alert></Centered>;
  }
  if (phase.kind === 'loading') {
    return <Centered><CircularProgress aria-label="Starting" /></Centered>;
  }
  if (phase.kind === 'app') return <AppHost bridge={bridge} state={phase.state} launch={launch} />;

  const connect = (): void => {
    bridge.connect(url.trim()).then(
      (deployment) => setPhase({ kind: 'confirm', deployment }),
      (error: unknown) => setPhase({ kind: 'connect', error: describe(error) }),
    );
  };

  const signIn = (deployment: HostDeployment): void => {
    cancelled.current = false;
    setPhase({ kind: 'signing-in', deployment });
    bridge.signIn().then(
      (state) => setPhase({ kind: 'app', state }),
      (error: unknown) =>
        setPhase(cancelled.current ? { kind: 'confirm', deployment } : { kind: 'confirm', deployment, error: describe(error) }),
    );
  };

  const cancelSignIn = (): void => {
    cancelled.current = true;
    void bridge.cancelSignIn().catch(() => undefined);
  };

  if (phase.kind === 'connect') {
    return (
      <Centered>
        <Box
          component="form"
          onSubmit={(event) => {
            event.preventDefault();
            connect();
          }}
          sx={{ width: '100%' }}
        >
          <Stack spacing={2}>
            <Typography component="h1" sx={HEADING}>Connect to your {productName()}</Typography>
            <TextField
              label="Deployment address"
              placeholder="https://elitea.example.com"
              value={url}
              onChange={(event) => setUrl(event.target.value)}
              slotProps={{ htmlInput: { inputMode: 'url', autoCapitalize: 'none', spellCheck: false } }}
              required
            />
            {phase.error !== undefined && <ErrorAlert text={phase.error} onDiagnose={onDiagnose} />}
            <Button type="submit" variant="contained" size="large">Continue</Button>
          </Stack>
        </Box>
      </Centered>
    );
  }

  const { deployment } = phase;
  return (
    <Centered>
      <Stack spacing={2} sx={{ width: '100%' }}>
        <Typography component="h1" sx={HEADING}>{deployment.displayName}</Typography>
        <Typography color="text.secondary" sx={{ textAlign: 'center', fontSize: '0.75rem' }}>{deployment.origin}</Typography>
        {phase.kind === 'confirm' && phase.error !== undefined && <ErrorAlert text={phase.error} onDiagnose={onDiagnose} />}
        {phase.kind === 'signing-in' ? (
          <Stack direction="row" spacing={2} sx={{ alignItems: 'center' }}>
            <CircularProgress size={20} />
            <Typography>Finish signing in in your browser.</Typography>
            <Button onClick={cancelSignIn}>{t('desktop.signIn.cancel', 'Cancel')}</Button>
          </Stack>
        ) : (
          <>
            <Button variant="contained" size="large" onClick={() => signIn(deployment)}>Sign in with your browser</Button>
            <Button onClick={() => setPhase({ kind: 'connect' })}>Use a different address</Button>
          </>
        )}
      </Stack>
    </Centered>
  );
}

/** The welcome card: brand mark, then the step — centred, ~480px, under a draggable title strip. */
function Centered({ children }: { children: ReactNode }) {
  return (
    <Box sx={{ minHeight: '100vh', display: 'flex', alignItems: 'center', justifyContent: 'center', p: 3, bgcolor: 'background.default' }}>
      <Box data-tauri-drag-region sx={{ position: 'fixed', top: 0, left: 0, right: 0, height: 38 }} />
      <Box
        data-testid="welcome-card"
        sx={{
          width: '100%',
          maxWidth: 480,
          px: 5,
          py: 5,
          border: 1,
          borderColor: 'divider',
          borderRadius: '12px',
          bgcolor: 'background.paper',
          display: 'flex',
          flexDirection: 'column',
          alignItems: 'center',
          gap: 3,
        }}
      >
        <BrandLogoFull style={{ height: '1.75rem', width: 'auto' }} />
        <Box sx={{ width: '100%' }}>{children}</Box>
      </Box>
    </Box>
  );
}
