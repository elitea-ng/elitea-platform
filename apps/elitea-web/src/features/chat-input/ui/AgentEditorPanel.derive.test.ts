import { describe, expect, it } from 'vitest';

import {
  canEditParticipant,
  isDetailsLoading,
  isEditSettingsDisabled,
  isPipelineParticipant,
  isPublicParticipant,
  isSelectedVersionPublished,
  resolveSelectedVersion,
  settingsTooltipTitle,
  showEditLlmSettingsButton,
  switchEntityTooltip,
} from './AgentEditorPanel.derive';

describe('isPipelineParticipant', () => {
  it('is true only for entitySettings.agentType === "pipeline"', () => {
    expect(isPipelineParticipant({ entitySettings: { agentType: 'pipeline' } } as never)).toBe(true);
    expect(isPipelineParticipant({ entitySettings: { agentType: 'chat' } } as never)).toBe(false);
    expect(isPipelineParticipant(undefined)).toBe(false);
  });
});

describe('isDetailsLoading', () => {
  it('is true when there is no name, or the details id does not match the active participant', () => {
    expect(isDetailsLoading(undefined, undefined)).toBe(true);
    expect(isDetailsLoading({ name: '' }, undefined)).toBe(true);
    expect(isDetailsLoading({ id: 'a', name: 'Agent' }, { entityMeta: { id: 'b' } } as never)).toBe(true);
    expect(isDetailsLoading({ id: 'a', name: 'Agent' }, { entityMeta: { id: 'a' } } as never)).toBe(false);
  });
});

describe('resolveSelectedVersion', () => {
  const versions = [
    { id: '00000001-0000-4000-8001-000000000000', name: 'base', status: 'draft', agentType: 'chat', createdAt: '2024-01-01' },
    { id: '00000002-0000-4000-8001-000000000000', name: 'v2', status: 'published', agentType: 'chat', createdAt: '2024-02-01' },
  ];
  it('finds by id first', () => {
    expect(resolveSelectedVersion(versions, '00000002-0000-4000-8001-000000000000')).toEqual(versions[1]);
  });
  it('falls back to the "base" version', () => {
    expect(resolveSelectedVersion(versions, 'missing')).toEqual(versions[0]);
  });
  it('is undefined when neither resolves (no first-item fallback, disclosed)', () => {
    expect(resolveSelectedVersion([versions[1] as (typeof versions)[number]], 'missing')).toBeUndefined();
  });
});

describe('isPublicParticipant', () => {
  it('compares entityMeta.projectId against the given public project id', () => {
    expect(isPublicParticipant({ entityMeta: { projectId: '00000001-0000-4000-8001-000000000000' } } as never, '00000001-0000-4000-8001-000000000000')).toBe(true);
    expect(isPublicParticipant({ entityMeta: { projectId: '00000002-0000-4000-8001-000000000000' } } as never, '00000001-0000-4000-8001-000000000000')).toBe(false);
    expect(isPublicParticipant(undefined, '00000001-0000-4000-8001-000000000000')).toBe(false);
  });
});

describe('canEditParticipant', () => {
  it('requires both !isPublic and hasEditPermission', () => {
    expect(canEditParticipant(false, true)).toBe(true);
    expect(canEditParticipant(true, true)).toBe(false);
    expect(canEditParticipant(false, false)).toBe(false);
  });
});

describe('isSelectedVersionPublished / isEditSettingsDisabled', () => {
  it('published + not public => settings disabled', () => {
    expect(isSelectedVersionPublished({ status: 'published' } as never)).toBe(true);
    expect(isSelectedVersionPublished({ status: 'draft' } as never)).toBe(false);
    expect(isSelectedVersionPublished(undefined)).toBe(false);

    expect(isEditSettingsDisabled(false, true)).toBe(true);
    expect(isEditSettingsDisabled(true, true)).toBe(false);
    expect(isEditSettingsDisabled(false, false)).toBe(false);
  });
});

describe('settingsTooltipTitle / switchEntityTooltip', () => {
  it('branches on pipeline/published/canEdit', () => {
    expect(settingsTooltipTitle(true, false, true)).toBe('Pipeline settings');
    expect(settingsTooltipTitle(true, false, false)).toBe('View pipeline settings');
    expect(settingsTooltipTitle(false, true, true)).toBe('Published versions are not editable');
    expect(settingsTooltipTitle(false, false, true)).toBe('Agent Settings');
    expect(settingsTooltipTitle(false, false, false)).toBe('View agent Settings');

    expect(switchEntityTooltip(true)).toBe('Switch Pipeline');
    expect(switchEntityTooltip(false)).toBe('Switch Agent');
  });
});

describe('showEditLlmSettingsButton (A14, ELITEA-0386)', () => {
  it('is true only when a handler is supplied AND the caller can edit', () => {
    const onEditLlmSettings = () => {};
    expect(showEditLlmSettingsButton(onEditLlmSettings, true)).toBe(true);
    expect(showEditLlmSettingsButton(onEditLlmSettings, false)).toBe(false);
    expect(showEditLlmSettingsButton(undefined, true)).toBe(false);
    expect(showEditLlmSettingsButton(undefined, false)).toBe(false);
  });
});
