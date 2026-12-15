/**
 * The Instructions editor's SKILL.md view (#3697). The stored Instructions stay
 * header-free; the editor shows a `---` / `name:` / `description:` / `---` block
 * built from Name and Description above them, and reads an edited block back
 * into the two fields. The view is derived, never stored.
 */
import { dump } from 'js-yaml';

import type { SkillWriteInput } from '../model/types';
import type { SkillHeaderConflict } from './skillImport';
import { brokenHeaderMessage, liftSkillHeader, splitFrontmatter } from './skillImport';

/** The part of a skill the editor text stands for. */
export interface EditorTriple {
  readonly name: string;
  readonly description: string;
  readonly instructions: string;
}

/** The editor text for a skill: its header block, a blank line, then the body. */
export function buildEditorText(value: EditorTriple): string {
  // A broken header is kept as typed so the user can mend it in place.
  if (brokenHeaderMessage(value.instructions) !== undefined) return value.instructions;
  const yaml = dump({ name: value.name, description: value.description }, { lineWidth: -1 });
  return `---\n${yaml}---\n\n${value.instructions}`;
}

export interface AppliedEditorText {
  readonly value: SkillWriteInput;
  /** Set only for a paste: header values that were kept out because a field held another value. */
  readonly conflicts: readonly SkillHeaderConflict[];
  /** True when the text was read as a pasted SKILL.md, so the view is rebuilt from the value. */
  readonly pasted: boolean;
}

const MAX_PASTED_HEADERS = 3;

/**
 * The skill after the editor text changed to `text`.
 *
 * Typed edit: a leading header is authoritative. Name and Description take its
 * values (an absent key empties the field, which then fails validation), its
 * other keys fill the version's frontmatter, and the rest is the body. Text
 * without a header leaves the fields alone. A header that is broken (bad YAML,
 * not closed) is kept verbatim in Instructions so `validateSkill` refuses to
 * save it.
 *
 * Paste (#3698): a whole SKILL.md (`pastedText`, the clipboard text) pasted over the text keeps the Name and
 * Description already in the form; the header's differing value comes back as a
 * conflict to offer. Up to three stacked headers are lifted, because pasting
 * above the editor's own block leaves two.
 */
export function applyEditorText(value: SkillWriteInput, text: string, pastedText: string | undefined): AppliedEditorText {
  // Only a paste that itself brings a header is a SKILL.md paste; a value pasted
  // into the `name:` line is a header edit like any other.
  const pasted = pastedText !== undefined && splitFrontmatter(pastedText) !== null && text.includes(pastedText.trim());
  if (brokenHeaderMessage(text) !== undefined) return { value: { ...value, instructions: text }, conflicts: [], pasted: false };
  if (!pasted) {
    const lifted = liftSkillHeader({ ...value, name: '', description: '', instructions: text });
    return { value: lifted ? lifted.value : { ...value, instructions: text }, conflicts: [], pasted: false };
  }
  let current: SkillWriteInput = { ...value, instructions: text };
  const conflicts: SkillHeaderConflict[] = [];
  for (let i = 0; i < MAX_PASTED_HEADERS && splitFrontmatter(current.instructions) !== null; i += 1) {
    const lifted = liftSkillHeader(current);
    if (!lifted) break;
    current = lifted.value;
    for (const conflict of lifted.conflicts) {
      if (!conflicts.some((seen) => seen.field === conflict.field)) conflicts.push(conflict);
    }
  }
  return { value: current, conflicts, pasted: true };
}
