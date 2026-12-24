/**
 * Public API — spec §3.3 (named exports only).
 *
 * Page templates (ADR-0062 stage 3): a whole page made of today's shared
 * frames, with named zones a screen fills. Each template has a Storybook page
 * in every variant and state. No screen uses them yet: screens move onto a
 * template in stage 5.
 */
export { AdminPageTemplate } from './ui/AdminPageTemplate';
export { EditorPageTemplate } from './ui/EditorPageTemplate';
export { ListPageTemplate } from './ui/ListPageTemplate';
export { ServicePageTemplate } from './ui/ServicePageTemplate';
export { SettingsLayoutTemplate } from './ui/SettingsLayoutTemplate';
export { SettingsPageTemplate } from './ui/SettingsPageTemplate';
export { WorkPageTemplate } from './ui/WorkPageTemplate';
/** @public */
export type { AdminPageTemplateProps } from './ui/AdminPageTemplate';
/** @public */
export type { EditorPageTemplateProps } from './ui/EditorPageTemplate';
/** @public */
export type { ListPageTemplateProps } from './ui/ListPageTemplate';
/** @public */
export type { ServicePageTemplateProps } from './ui/ServicePageTemplate';
/** @public */
export type { SettingsLayoutTemplateProps } from './ui/SettingsLayoutTemplate';
/** @public */
export type { SettingsPageTemplateProps } from './ui/SettingsPageTemplate';
/** @public */
export type { WorkPageTemplateProps } from './ui/WorkPageTemplate';
