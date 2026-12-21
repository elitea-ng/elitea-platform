/**
 * `models.json` values that are references, not literals.
 *
 * Pi lets a provider's `apiKey` be a literal, an environment reference
 * (`$NAME`, `${NAME}`, with `$$` and `$!` as escapes) or a shell command
 * (`!command`). Pi's own resolver is not part of its public package surface,
 * so the environment rule is mirrored here. A command is NOT executed by this
 * extension: Pi runs it itself whenever it needs the key (no stored sign-in),
 * and the extension must never copy its output into the credential store.
 *
 * Resolved values are returned to the caller and never logged.
 */

const ENV_NAME = /^[A-Za-z_][A-Za-z0-9_]*$/;
const ENV_NAME_PREFIX = /^[A-Za-z_][A-Za-z0-9_]*/;

export type ConfigValue =
  | { kind: "literal"; value: string }
  /** An environment template that resolved to a value. */
  | { kind: "env"; value: string }
  /** An environment template whose variables are unset or empty. */
  | { kind: "missing-env"; names: string[] }
  /** A `!command` reference: left to Pi. */
  | { kind: "command" };

export function resolveConfigValue(config: string, env: NodeJS.ProcessEnv = process.env): ConfigValue {
  if (config.startsWith("!")) return { kind: "command" };
  let out = "";
  const names: string[] = [];
  const missing: string[] = [];
  let index = 0;
  while (index < config.length) {
    const dollar = config.indexOf("$", index);
    if (dollar < 0) {
      out += config.slice(index);
      break;
    }
    out += config.slice(index, dollar);
    const next = config[dollar + 1];
    if (next === "$" || next === "!") {
      out += next;
      index = dollar + 2;
      continue;
    }
    let name: string | undefined;
    if (next === "{") {
      const end = config.indexOf("}", dollar + 2);
      if (end < 0) {
        out += "$";
        index = dollar + 1;
        continue;
      }
      const candidate = config.slice(dollar + 2, end);
      if (!ENV_NAME.test(candidate)) {
        out += config.slice(dollar, end + 1);
        index = end + 1;
        continue;
      }
      name = candidate;
      index = end + 1;
    } else {
      const match = config.slice(dollar + 1).match(ENV_NAME_PREFIX);
      if (!match) {
        out += "$";
        index = dollar + 1;
        continue;
      }
      name = match[0];
      index = dollar + 1 + name.length;
    }
    names.push(name);
    const value = env[name];
    if (value) out += value;
    else missing.push(name);
  }
  if (missing.length > 0) return { kind: "missing-env", names: missing };
  return names.length > 0 ? { kind: "env", value: out } : { kind: "literal", value: out };
}
