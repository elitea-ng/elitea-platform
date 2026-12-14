/**
 * How the sink form changes when its type, format or authentication mode
 * changes (ADR-0058 E4.17, issue 2666): each change resets what the new
 * choice cannot take, and typed credentials never follow the form to
 * another receiver or mode.
 */
import { authModesFor, framingsFor, typeDefaults, type SinkProfile, type SinkType } from './adminSinkCatalog';
import type { SinkForm } from './adminSinkForm';

/**
 * Typed credentials never follow the form to another receiver or another
 * authentication mode: a header typed for one would be sent as another.
 */
function withoutTypedCredentials(form: SinkForm): SinkForm {
  return { ...form, secrets: {}, headers: [{ name: '', value: '' }], replacing: [] };
}

/**
 * A type change resets what the new type cannot take: the format, framing
 * and auth mode, the batch limit and egress allowlist, and every typed
 * credential.
 */
export function withType(form: SinkForm, type: SinkType, profile: SinkProfile): SinkForm {
  return {
    ...withoutTypedCredentials(form),
    type,
    ...typeDefaults(type, profile),
    maxBatchBytes: '',
    egressAllowlist: '',
  };
}

/** An authentication mode change drops the typed credentials of the previous mode. */
export function withAuthMode(form: SinkForm, authMode: string): SinkForm {
  return authMode === form.authMode ? form : { ...withoutTypedCredentials(form), authMode };
}

/** A format change keeps framing and auth valid. */
export function withFormat(form: SinkForm, format: string): SinkForm {
  const framings = framingsFor(form.type, format);
  const authModes = authModesFor(form.type, format);
  const next = {
    ...form,
    format,
    framing: framings.includes(form.framing) ? form.framing : (framings[0] ?? 'envelope'),
  };
  return withAuthMode(next, authModes.includes(form.authMode) ? form.authMode : (authModes[0] ?? 'hmac'));
}
