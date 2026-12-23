import { t } from '@/shared/i18n';

/**
 * What the Publishing Terms say, for an agent and for a skill.
 *
 * Every sentence is a statement about what the server does, checked against
 * the code on 2026-12-22. When the server changes, change the sentence:
 *
 *  - "a copy": `publishTx` clones the version into a published row, and the
 *    Marketplace twin copies name, description, icon and the version's text
 *    fields (`eliteacore/catalog_mirror.go`);
 *  - "left out": the twin carries no tool or skill attachment rows
 *    (`catalog_mirror.go`), so no toolkit, connection, data source or credential
 *    is published;
 *  - "skills and sub-agents": the attached skills are frozen into the published
 *    version and the sub-agents are embedded as hidden copies, which the
 *    Marketplace listing leaves out (`publish_core.go`, `embedSubAgents`);
 *  - "refused": `runPublishValidation` (agent) and `skillpublish/validate.go`
 *    (skill) list what is a blocking issue; a warning does not refuse;
 *  - "administrators": the moderation permission can yank a version or delist
 *    a listing (`eliteacore/marketplace_manage.go`);
 *  - "usage data": the Marketplace computes hires, retention and dismissals
 *    per listing (`marketplace/signals.go`);
 *  - skill "package files": the skill publish copies name, description,
 *    instructions and tags, and no file (`skillpublish/publish.go`).
 *
 * A function, not a constant: `t()` reads the live bundle, and a constant
 * would freeze the language loaded when this module was first imported.
 */
export type PublishingTermsKind = 'agent' | 'skill';

export interface PublishingTermsBlock {
  readonly id: 'published' | 'before' | 'after';
  readonly heading: string;
  readonly lines: readonly string[];
}

function agentBlocks(): readonly PublishingTermsBlock[] {
  return [
    {
      id: 'published',
      heading: t('shared.ui.publishingTerms.published', '1. What is published'),
      lines: [
        t(
          'shared.ui.publishingTerms.agent.copy',
          'A copy of this version is published. Later changes to your draft do not change it.',
        ),
        t(
          'shared.ui.publishingTerms.agent.leftOut',
          'Left out: credentials and API keys, and toolkits with their connections and data sources. People who use your agent connect their own.',
        ),
        t(
          'shared.ui.publishingTerms.agent.attached',
          'Attached skills and sub-agents are included. Their instructions become part of the published agent, and they are not listed in the Marketplace on their own.',
        ),
        t(
          'shared.ui.publishingTerms.agent.confidential',
          'Make sure the name, description, instructions and conversation starters hold nothing confidential.',
        ),
      ],
    },
    {
      id: 'before',
      heading: t('shared.ui.publishingTerms.before', '2. Before you publish'),
      lines: [
        t(
          'shared.ui.publishingTerms.agent.name',
          'Give the agent a clear, specific name (at least 3 characters) and a description of what it does.',
        ),
        t('shared.ui.publishingTerms.agent.tag', 'Add at least one tag.'),
        t(
          'shared.ui.publishingTerms.agent.instructions',
          'Write complete instructions (at least 50 characters), with no passwords or API keys.',
        ),
        t(
          'shared.ui.publishingTerms.agent.starters',
          'Add a welcome message and conversation starters. They are recommended and do not block publishing.',
        ),
        t(
          'shared.ui.publishingTerms.agent.refused',
          'Publishing is refused when the name or description is placeholder text, the name is too short, there is no tag, the instructions are too short, are placeholder text or look like a secret, or the model is not a shared platform model.',
        ),
      ],
    },
    afterBlock('agent'),
  ];
}

function skillBlocks(): readonly PublishingTermsBlock[] {
  return [
    {
      id: 'published',
      heading: t('shared.ui.publishingTerms.published', '1. What is published'),
      lines: [
        t(
          'shared.ui.publishingTerms.skill.text',
          'The full text of this version is published: name, description and instructions. Nothing is removed from it.',
        ),
        t(
          'shared.ui.publishingTerms.skill.tags',
          'The tags and the category you choose are published with it. Package files are not published.',
        ),
        t(
          'shared.ui.publishingTerms.skill.confidential',
          'Make sure the text holds no passwords, API keys or other confidential content.',
        ),
      ],
    },
    {
      id: 'before',
      heading: t('shared.ui.publishingTerms.before', '2. Before you publish'),
      lines: [
        t(
          'shared.ui.publishingTerms.skill.name',
          'Give the skill a clear, specific name and a description of at least 50 characters.',
        ),
        t(
          'shared.ui.publishingTerms.skill.instructions',
          'Write complete instructions (at least 100 characters), add at least one tag and set a custom icon.',
        ),
        t(
          'shared.ui.publishingTerms.skill.refused',
          'Publishing is refused when one of these is missing, when the name, description or instructions are placeholder text, or when the text looks like a secret.',
        ),
      ],
    },
    afterBlock('skill'),
  ];
}

function afterBlock(kind: PublishingTermsKind): PublishingTermsBlock {
  const visible =
    kind === 'agent'
      ? t(
          'shared.ui.publishingTerms.agent.visible',
          'Everyone who can open the Marketplace can see and use this agent.',
        )
      : t(
          'shared.ui.publishingTerms.skill.visible',
          'Everyone who can open the Marketplace can see and use this skill.',
        );
  return {
    id: 'after',
    heading: t('shared.ui.publishingTerms.after', '3. After you publish'),
    lines: [
      visible,
      t('shared.ui.publishingTerms.adminRemove', 'Administrators can remove it from the Marketplace at any time.'),
      t('shared.ui.publishingTerms.unpublish', 'You can unpublish it yourself.'),
      t('shared.ui.publishingTerms.usage', 'Usage data can be collected.'),
    ],
  };
}

export function getPublishingTermsBlocks(kind: PublishingTermsKind): readonly PublishingTermsBlock[] {
  return kind === 'agent' ? agentBlocks() : skillBlocks();
}
