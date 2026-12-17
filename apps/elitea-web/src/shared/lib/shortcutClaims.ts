/**
 * Shortcuts a route can CLAIM from the app shell (issue 3988).
 *
 * The desktop shell binds ⌘K / Ctrl+K to its command palette, both as an
 * in-page key and through the host's menu bar (which never reaches the page
 * as a key). A route that has its own use for the chord — the DeepWiki page's
 * search — claims it while mounted; the shell asks here first and hands the
 * chord to the claim instead of opening its palette. Outside a claiming route
 * the shell keeps the chord.
 *
 * Deterministic by construction: the shell decides, so the outcome does not
 * depend on which keydown listener was registered first. Claims stack: the
 * newest live claim wins, and releasing it restores the one under it.
 */

/** The chords a route can claim. */
export type ClaimableShortcut = 'mod+k';

/** Receives the key event, or `null` when the chord arrived as a host menu command. */
export type ShortcutClaim = (event: KeyboardEvent | null) => void;

const claims = new Map<ClaimableShortcut, ShortcutClaim[]>();

/** Claim `shortcut` until the returned release is called. */
export function claimShortcut(shortcut: ClaimableShortcut, claim: ShortcutClaim): () => void {
  const stack = claims.get(shortcut) ?? [];
  stack.push(claim);
  claims.set(shortcut, stack);
  return () => {
    const live = claims.get(shortcut) ?? [];
    const at = live.lastIndexOf(claim);
    if (at !== -1) live.splice(at, 1);
  };
}

/** The live claim on `shortcut`, if a route holds one. */
export function claimedShortcut(shortcut: ClaimableShortcut): ShortcutClaim | undefined {
  return claims.get(shortcut)?.at(-1);
}
