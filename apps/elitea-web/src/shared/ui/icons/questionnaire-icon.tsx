/**
 * Ported byte-for-byte from `EliteaUI/src/assets/questionnaire.svg` (EliteaAI/EliteaUI `42e39404`,
 * git blob `63fcc725`, the same as `svg/questionnaire-icon.svg` here).
 *
 * Drawn with strokes (`fill="none"`, `stroke="currentColor"`), unlike the other 10 icons of
 * this port: a parent rule that sets `fill` on `svg path` fills its outline solid,
 * so such a parent sets `stroke` for it instead.
 *
 * @public Icon surface: the set's glyph for the MUI icons it pairs with; their call sites move
 * to it in a later change, so this export exists ahead of its first consumer.
 *
 * Fixed size, 16×16 px from the SVG, not MUI's 1em box: `fontSize` and `sx` do not size it,
 * so the change that moves a call site to it sets the size there.
 */
export { default as QuestionnaireIcon } from './svg/questionnaire-icon.svg?react';
