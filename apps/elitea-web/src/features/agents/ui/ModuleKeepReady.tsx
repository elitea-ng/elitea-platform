import type { ReactNode } from 'react';

import { KeepReadySwitch } from './KeepReadySwitch';

/**
 * What the agent page knows about "Keep ready" of the built-in modules
 * (ADR-0073): the modules kept ready (the version's `meta.keep_ready_modules`,
 * form state saved with the version), about how many tokens each adds (the
 * server's `internal_tool_tokens`), and which ones the chosen model cannot take.
 */
export interface ModuleKeepReadyState {
  readonly modules: readonly string[];
  readonly onChange: (next: readonly string[]) => void;
  /** Module name to about how many tokens its definitions add; a module without a number is not offered. */
  readonly tokens: Readonly<Record<string, number>>;
  /** The kept modules that do not fit the model. */
  readonly doNotFit: ReadonlySet<string>;
  /** The kept modules whose fit the page cannot tell, because an entry before them has no size. */
  readonly fitUnknown: ReadonlySet<string>;
}

export interface ModuleKeepReadyProps {
  readonly name: string;
  /** The module's name as the page shows it: the switch is named after it for a screen reader. */
  readonly title: string;
  /** Absent: Keep ready is not offered here (a pipeline, a read-only view). */
  readonly state: ModuleKeepReadyState | undefined;
  /** The module is on for the agent: Keep ready is about a module the agent has. */
  readonly moduleOn: boolean;
  readonly disabled?: boolean | undefined;
}

/** The Keep ready switch under a module, shown only for a module that is on and has a size. */
export function ModuleKeepReady({ name, title, state, moduleOn, disabled }: ModuleKeepReadyProps): ReactNode {
  const tokens = state?.tokens[name];
  if (state === undefined || !moduleOn || tokens === undefined) return null;
  const kept = state.modules.includes(name);
  return (
    <KeepReadySwitch
      name={`module-${name}`}
      checked={kept}
      onCheckedChange={(checked) => state.onChange(checked ? [...state.modules, name] : state.modules.filter((entry) => entry !== name))}
      tokens={tokens}
      doesNotFit={state.doNotFit.has(name)}
      fitUnknown={state.fitUnknown.has(name)}
      displayName={title}
      disabled={disabled}
    />
  );
}
