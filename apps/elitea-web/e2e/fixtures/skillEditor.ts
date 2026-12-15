import { expect, type Locator } from '@playwright/test';
import { load } from 'js-yaml';

/**
 * #3697: a skill's Instructions editor opens with the SKILL.md header
 * (`---` / name / description / `---`, a blank line) above the stored body.
 * The stored instructions stay header-free, so a journey that reads the editor
 * back splits the header from the body and asserts each.
 */
export function splitSkillEditorValue(value: string): { header: Record<string, unknown>; body: string } {
  const match = /^---\n([\s\S]*?)\n---\n\n?([\s\S]*)$/.exec(value);
  if (!match) throw new Error(`the skill editor shows no SKILL.md header: ${JSON.stringify(value.slice(0, 120))}`);
  return { header: load(match[1] ?? '') as Record<string, unknown>, body: match[2] ?? '' };
}

/**
 * Waits for the editor to show `body` under a header. `header` names the Name
 * and Description the header must carry (they come from the form's fields).
 */
export async function expectSkillInstructions(
  editor: Locator,
  body: string,
  header: { name?: string; description?: string } = {},
  options: { timeout?: number } = {},
): Promise<void> {
  await expect
    .poll(async () => splitSkillEditorValue(await editor.inputValue()), { timeout: options.timeout ?? 10_000 })
    .toMatchObject({ body, header });
}
