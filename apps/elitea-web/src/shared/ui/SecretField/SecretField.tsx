import type { ChangeEvent, ClipboardEvent, DragEvent, MouseEvent, ReactNode } from 'react';
import { useCallback, useState } from 'react';

// [S1-H] Same fallback rationale `BaseModal`'s doc comment records for
// `CloseIcon`, and the exact icons the baseline's own `SecretField.jsx`
// reaches for directly (not one of its custom SVGs): `Visibility`/
// `VisibilityOff` from `@mui/icons-material`.
import Visibility from '@mui/icons-material/Visibility';
import VisibilityOff from '@mui/icons-material/VisibilityOff';
import Box from '@mui/material/Box';
import IconButton from '@mui/material/IconButton';
import InputAdornment from '@mui/material/InputAdornment';
import type { SelectChangeEvent } from '@mui/material/Select';
import type { Theme } from '@mui/material/styles';
import TextField from '@mui/material/TextField';
import ToggleButton from '@mui/material/ToggleButton';
import ToggleButtonGroup from '@mui/material/ToggleButtonGroup';

import { t } from '@/shared/i18n';

import { CREATE_SECRET_VALUE, SecretSelect } from './SecretSelect';
import type { SecretFieldEntry, SecretFieldMode, SecretFieldSecretsOptions } from './SecretField.types';

// Re-exported so existing importers of these names from this file (e.g.
// this folder's `index.ts`) keep working unchanged — see
// `SecretField.types.ts`'s own doc comment for why the definitions moved
// out of this file.
export type { SecretFieldMode, SecretOption, SecretFieldSecretsOptions } from './SecretField.types';

/** @public Matches the baseline's `{{secret.NAME}}` reference syntax. Exported so a caller can detect the shape without duplicating the pattern. */
export const SECRET_REFERENCE_RE = /^{{secret\.([A-Za-z0-9_]+)}}$/;

/**
 * What a toolkit read serves in the place of a value it does not show. Sent
 * back unchanged, it keeps the stored value, so the field stays empty and
 * says that a value is saved.
 */
const SAVED_VALUE_MARK = '{{secret.withheld_on_export}}';

/** The value and the help text the password entry shows: for a saved value none, and a sentence that says so. */
function shownEntry(value: string, helperText: string | undefined): { readonly value: string; readonly helperText: string | undefined } {
  if (value !== SAVED_VALUE_MARK) return { value, helperText };
  return { value: '', helperText: helperText ?? t('shared.ui.secretField.savedValue', 'A value is saved. Type a new value to replace it.') };
}

function initialMode(value: string, secrets: SecretFieldSecretsOptions | undefined): SecretFieldMode {
  return secrets && value !== SAVED_VALUE_MARK && SECRET_REFERENCE_RE.test(value) ? 'secret' : 'password';
}

/** @public shared/ui component API — consumed once a features/widgets/pages caller exists (none does yet in this pass). */
export interface SecretFieldProps {
  value: string;
  onChange: (value: string) => void;
  label: string;
  /** Used as both the underlying control's DOM `id` (for label association) and its HTML `name` attribute (for autofill/form submission) — the baseline kept these separate, unified here to stay in budget. */
  name?: string;
  required?: boolean;
  disabled?: boolean;
  error?: boolean;
  helperText?: string;
  /** How the raw value is entered: see {@link SecretFieldEntry}. Defaults: a single line, with the show/hide toggle. */
  entry?: SecretFieldEntry;
  /** Fires when the value transitions from masked to shown — e.g. for an audit-log call. Never fires on hide. */
  onReveal?: () => void;
  /** Fires on blur of the password field — a commit signal for callers that want to persist on blur rather than per keystroke (replaces the baseline's `onInputBlur`). */
  onSave?: () => void;
  secrets?: SecretFieldSecretsOptions;
}

// Printable ASCII only (space through tilde) — matches the baseline's
// `[^\x20-\x7E]` intent without the `\x` escapes (kept simple to read, and
// sidesteps any doubt about oxlint's `no-control-regex`-style rules, since
// neither boundary character is itself a control code).
const NON_PRINTABLE_ASCII_RE = /[^ -~]/g;
/** The multiline variant keeps line feeds: they are the value (a PEM key's lines). */
const NON_PRINTABLE_ASCII_EXCEPT_LF_RE = /[^ -~\n]/g;
const CARRIAGE_RETURNS_RE = /\r\n?/g;

/** A raw value as the field stores it: printable ASCII, plus line feeds when the field is multiline. */
function sanitizeSecretInput(raw: string, multiline: boolean): string {
  if (!multiline) return raw.replace(NON_PRINTABLE_ASCII_RE, '');
  return raw.replace(CARRIAGE_RETURNS_RE, '\n').replace(NON_PRINTABLE_ASCII_EXCEPT_LF_RE, '');
}

/**
 * Masks a textarea's text while it is hidden. A textarea has no
 * `type="password"`, so the mask is the text-security property (every
 * engine the web and desktop builds run on), with a blur where an engine
 * lacks it. The mask is VISUAL, as a password input's is: the value is in
 * the DOM either way. Copy, cut and drag are refused while masked, as a
 * password input refuses them.
 */
const MASKED_TEXTAREA_SX = {
  '& textarea': {
    WebkitTextSecurity: 'disc',
    '@supports not (-webkit-text-security: disc)': { filter: 'blur(4px)' },
  },
} as const;

function refuseWhileMasked(event: ClipboardEvent<HTMLElement> | DragEvent<HTMLElement>): void {
  event.preventDefault();
}

interface PasswordFieldProps {
  name: string | undefined;
  label: string;
  value: string;
  onChange: (event: ChangeEvent<HTMLInputElement>) => void;
  onBlur: (() => void) | undefined;
  disabled: boolean;
  required: boolean;
  error: boolean | undefined;
  helperText: string | undefined;
  showPassword: boolean;
  onToggleVisibility: (() => void) | undefined;
  multiline: boolean;
}

/** The masked/plain text entry, split out to keep `SecretField` under the §3.5 cyclomatic-complexity budget. This is the reveal/mask toggle target — see the component doc comment's mutation-proof note. */
function PasswordField({
  name,
  label,
  value,
  onChange,
  onBlur,
  disabled,
  required,
  error,
  helperText,
  showPassword,
  onToggleVisibility,
  multiline,
}: PasswordFieldProps): ReactNode {
  const toggleLabel = showPassword
    ? t('shared.ui.secretField.hideValue', 'Hide value')
    : t('shared.ui.secretField.showValue', 'Show value');

  return (
    <TextField
      variant="standard"
      fullWidth
      autoComplete="off"
      id={name}
      name={name}
      label={label}
      value={value}
      disabled={disabled}
      required={required}
      onChange={onChange}
      onBlur={onBlur}
      // A textarea has no password type: the multiline field masks with MASKED_TEXTAREA_SX instead.
      type={multiline || showPassword ? 'text' : 'password'}
      error={error}
      helperText={helperText}
      {...(multiline
        ? {
            multiline: true,
            minRows: 4,
            maxRows: 12,
            ...(showPassword
              ? {}
              : { sx: MASKED_TEXTAREA_SX, onCopy: refuseWhileMasked, onCut: refuseWhileMasked, onDragStart: refuseWhileMasked }),
          }
        : {})}
      slotProps={{
        ...(multiline ? { htmlInput: { spellCheck: false, 'data-masked': showPassword ? 'false' : 'true' } } : {}),
        input: {
          endAdornment: onToggleVisibility && (
            <InputAdornment position="end">
              <IconButton
                aria-label={toggleLabel}
                edge="end"
                size="small"
                onClick={onToggleVisibility}
              >
                {showPassword ? <VisibilityOff fontSize="small" /> : <Visibility fontSize="small" />}
              </IconButton>
            </InputAdornment>
          ),
        },
      }}
    />
  );
}

/** Resolves a toggle tab's label — `secrets.tabLabels` override, else the `t()` default. Split out so `SecretField` doesn't carry the optional-chain lookups itself (§3.5 complexity budget). */
function resolveTabLabel(secrets: SecretFieldSecretsOptions | undefined, mode: SecretFieldMode): string {
  const custom = secrets?.tabLabels?.[mode];
  if (custom) return custom;
  return mode === 'secret'
    ? t('shared.ui.secretField.secretTab', 'Secret')
    : t('shared.ui.secretField.passwordTab', 'Password');
}

/**
 * A field that holds either a raw (masked) value or a reference to an
 * existing named secret, with a toggle between the two entry modes. Ported
 * from `apps/elitea-ui/src/[fsd]/shared/ui/secret-field/SecretField.jsx`.
 *
 * **Deliberate API deviation (this unit's central redesign task):** the
 * baseline reads `useSelector`/`useSecretsListQuery` (RTK-Query) directly
 * and calls `useCheckPermission(PERMISSIONS.secrets.create)` internally —
 * all Redux/entity/permissions coupling `shared/ui` cannot have (layer rule
 * R-L1). Redesigned as pure props/callbacks: `secrets.options` replaces the
 * query result, `secrets.onRefresh` replaces `refetch`, `secrets.canCreate`
 * replaces the internal permission check (the caller computes it), and
 * `secrets.onCreate` replaces the baseline's internal
 * `window.open(buildUrl(...))` (which itself depended on `RouteDefinitions`/
 * `getBasename()`/`useSelectedProjectId`/Redux `personal_project_id` — all
 * app-level). When `secrets` is omitted entirely, this renders as a plain
 * masked text field with no mode toggle, which is new relative to the
 * baseline (the baseline always rendered both modes) but a strict
 * generalisation: every baseline call site passed a `secrets`-shaped
 * config, so nothing existing loses capability.
 *
 * Other deviations:
 *  - `onReveal`/`onSave` are new, optional callbacks. `onSave` replaces the
 *    baseline's `onInputBlur` (`SecretManagementInput` wired `textFieldProps
 *    .onBlur`); `onReveal` is new — an audit-friendly hook a caller can use
 *    to log/gate an actual reveal, since real secret values may need a
 *    permission check the baseline's client-only `showPassword` toggle
 *    never had.
 *  - The baseline's custom `Toggle`/`SingleSelect` (with a `headerEnd`
 *    render prop for the refresh button living inside the dropdown) are
 *    replaced with plain MUI `ToggleButtonGroup`/`Select`, matching the
 *    precedent unit S7 set in `shared/ui/cron/`. The refresh action moves
 *    next to the select instead of inside its popup — a real interactive
 *    control nested in a `Select`'s adornment fights the popup's own click
 *    handling (a known MUI footgun) for no benefit here.
 *  - `tooltipDescription`'s label-becomes-tooltip layout switch is dropped
 *    for a single, simpler always-labelled layout; a caller wanting a
 *    description can render one beside this component.
 */
export function SecretField({
  value,
  onChange,
  label,
  name,
  required = true,
  disabled = false,
  error,
  helperText,
  entry,
  onReveal,
  onSave,
  secrets,
}: SecretFieldProps): ReactNode {
  const multiline = entry?.multiline === true;
  const shown = shownEntry(value, helperText);
  const visibilityToggle = entry?.visibilityToggle !== false;
  const [mode, setMode] = useState<SecretFieldMode>(() => initialMode(value, secrets));
  const [showPassword, setShowPassword] = useState(false);

  const handleToggleVisibility = useCallback(() => {
    setShowPassword((prev) => {
      const next = !prev;
      if (next) onReveal?.();
      return next;
    });
  }, [onReveal]);

  const handleModeChange = useCallback(
    (_event: MouseEvent<HTMLElement>, nextMode: SecretFieldMode | null): void => {
      if (!nextMode || nextMode === mode) return;
      setMode(nextMode);
      // A saved value stays until the person types or selects another one.
      if (value !== SAVED_VALUE_MARK) onChange('');
    },
    [mode, onChange, value],
  );

  const handlePasswordChange = useCallback(
    (event: ChangeEvent<HTMLInputElement>): void => {
      onChange(sanitizeSecretInput(event.target.value, multiline));
    },
    [onChange, multiline],
  );

  const handleSecretChange = useCallback(
    (event: SelectChangeEvent<string>): void => {
      const next = event.target.value;
      if (next === CREATE_SECRET_VALUE) {
        secrets?.onCreate?.();
        return;
      }
      onChange(next);
    },
    [onChange, secrets],
  );

  const showToggle = secrets != null && secrets.disableToggle !== true;
  const secretTabLabel = resolveTabLabel(secrets, 'secret');
  const passwordTabLabel = resolveTabLabel(secrets, 'password');

  return (
    <Box sx={{ display: 'flex', alignItems: 'flex-end', gap: (theme: Theme) => theme.spacing(1) }}>
      {mode === 'secret' && secrets ? (
        <SecretSelect
          name={name}
          label={label}
          value={shown.value}
          onChange={handleSecretChange}
          secrets={secrets}
          disabled={disabled}
          required={required}
          error={error}
          helperText={shown.helperText}
        />
      ) : (
        <PasswordField
          name={name}
          label={label}
          value={shown.value}
          onChange={handlePasswordChange}
          onBlur={onSave}
          disabled={disabled}
          required={required}
          error={error}
          helperText={shown.helperText}
          showPassword={showPassword}
          onToggleVisibility={visibilityToggle ? handleToggleVisibility : undefined}
          multiline={multiline}
        />
      )}
      {showToggle && (
        <ToggleButtonGroup
          exclusive
          size="small"
          value={mode}
          onChange={handleModeChange}
          disabled={disabled}
          aria-label={t('shared.ui.secretField.modeToggleLabel', 'Value type')}
        >
          <ToggleButton value="secret">{secretTabLabel}</ToggleButton>
          <ToggleButton value="password">{passwordTabLabel}</ToggleButton>
        </ToggleButtonGroup>
      )}
    </Box>
  );
}
