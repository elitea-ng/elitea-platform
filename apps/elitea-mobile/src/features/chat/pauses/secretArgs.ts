/** Argument names that hold a secret: their values stay hidden until tapped. */
const SECRET_NAME =
  /(pass(word|wd|phrase)?|secret|token|credential|authorization|cookie|private[_-]?key|api[_-]?key|access[_-]?key|client[_-]?key|signing[_-]?key|bearer|session[_-]?id|otp|^pin$|^pwd$|^key$|^auth$)/i;
/** Values that are a secret whatever they are called: bearer and basic headers, key blocks, common token shapes, a password in an address. */
const SECRET_VALUE =
  /(-----BEGIN [A-Z ]*PRIVATE KEY-----|\b(bearer|basic)\s+[\w+/=.~-]{12,}|\bgh[pousr]_\w{20,}|\bgithub_pat_\w{20,}|\bglpat-[\w-]{16,}|\bxox[abprs]-[\w-]{10,}|\bsk-[\w-]{16,}|\bAKIA[A-Z0-9]{16}\b|\beyJ[\w-]{8,}\.[\w-]{8,}\.|:\/\/[^/\s:@]+:[^/\s@]+@)/i;

/** Whether an argument holds a secret: by its name, its text, or anything inside it. */
export function isSecretArg(name: string, value: unknown, depth = 0): boolean {
  // Too deep to look through: hidden, one tap shows it.
  if (depth > 8) return true;
  if (value === null || typeof value === 'boolean' || value === '') return false;
  if (SECRET_NAME.test(name) && !isCount(name, value)) return true;
  if (typeof value === 'string') return SECRET_VALUE.test(value) || hasSecretJson(value, depth);
  if (typeof value !== 'object') return false;
  // A list's items have no names of their own: the list's name has been looked at.
  return Object.entries(value).some(([key, inner]) => isSecretArg(Array.isArray(value) ? '' : key, inner, depth + 1));
}

/** `max_tokens: 500` counts tokens; it is not one. */
function isCount(name: string, value: unknown): boolean {
  return typeof value === 'number' && /tokens/i.test(name);
}

/** Tools often take a JSON text as an argument: it is read like the object it is. */
function hasSecretJson(value: string, depth: number): boolean {
  if (!/^\s*[[{]/.test(value)) return false;
  try {
    return isSecretArg('', JSON.parse(value) as unknown, depth + 1);
  } catch {
    return false;
  }
}
