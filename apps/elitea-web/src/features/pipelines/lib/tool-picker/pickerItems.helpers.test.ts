import { describe, expect, it } from 'vitest';

import { NESTING_REASON, PIPELINE_HOST_TIER, SWARM_REASON } from './agentNesting.helpers';
import {
  DUPLICATE_APPLICATION_NAME_REASON,
  DUPLICATE_NAME_REASON,
  INTERRUPT_REASON,
  attachmentUnavailableReason,
  buildApplicationPickerItems,
  buildToolkitPickerItems,
  markUnavailableToolkitItems,
} from './pickerItems.helpers';

describe('pickerItems.helpers', () => {
  describe('buildToolkitPickerItems', () => {
    it('pins in-use attached toolkits first and disables duplicate names from rows', () => {
      const items = buildToolkitPickerItems({
        attachedTools: [{ id: '00000001-0000-4000-8001-000000000000', type: 'github', name: 'GitHub', toolkit_name: 'gh' }],
        rows: [
          { id: '00000001-0000-4000-8001-000000000000', type: 'github', name: 'GitHub', toolkit_name: 'gh' },
          { id: '00000002-0000-4000-8001-000000000000', type: 'github', name: 'GitHub Duplicate', toolkit_name: 'gh' },
          { id: '00000003-0000-4000-8001-000000000000', type: 'jira', name: 'Jira', toolkit_name: 'jira' },
        ],
        usedNames: new Set(['gh']),
      });

      expect(items).toHaveLength(3);
      expect(items[0]).toMatchObject({ id: '00000001-0000-4000-8001-000000000000', inUse: true, isAttached: true, disabledReason: '' });
      expect(items[1]).toMatchObject({
        id: '00000002-0000-4000-8001-000000000000',
        inUse: false,
        disabledReason: DUPLICATE_NAME_REASON('gh'),
      });
      expect(items[2]).toMatchObject({ id: '00000003-0000-4000-8001-000000000000', inUse: false, disabledReason: '' });
    });

    it('filters pinned items by search query', () => {
      const items = buildToolkitPickerItems({
        attachedTools: [{ id: '00000001-0000-4000-8001-000000000000', type: 'github', name: 'GitHub', toolkit_name: 'gh' }],
        rows: [],
        usedNames: new Set(['gh']),
        query: 'jira',
      });
      expect(items).toEqual([]);
    });
  });

  describe('buildApplicationPickerItems (EL-7085)', () => {
    it('excludes current pipeline id, pins in-use attachments, and disables invalid candidates', () => {
      const items = buildApplicationPickerItems({
        excludeId: '00000100-0000-4000-8001-000000000000',
        hostTier: PIPELINE_HOST_TIER,
        attachedTools: [
          {
            type: 'application',
            name: 'PinnedAgent',
            settings: { application_id: '00000010-0000-4000-8001-000000000000' },
          },
        ],
        allAttachedTools: [
          {
            type: 'application',
            name: 'PinnedAgent',
            settings: { application_id: '00000010-0000-4000-8001-000000000000' },
          },
        ],
        usedNames: new Set(['PinnedAgent']),
        rows: [
          { id: '00000100-0000-4000-8001-000000000000', name: 'SelfPipeline' },
          { id: '00000010-0000-4000-8001-000000000000', name: 'PinnedAgent' },
          { id: '00000011-0000-4000-8001-000000000000', name: 'SwarmBot', has_swarm: true },
          { id: '00000012-0000-4000-8001-000000000000', name: 'DeepBot', agent_subtree_tiers: 6, max_agent_nesting_tiers: 6 },
          { id: '00000013-0000-4000-8001-000000000000', name: 'InterruptPipe', has_interrupt: true },
          { id: '00000014-0000-4000-8001-000000000000', name: 'PinnedAgent' },
          { id: '00000015-0000-4000-8001-000000000000', name: 'ValidAgent', agent_subtree_tiers: 5, max_agent_nesting_tiers: 6 },
        ],
      });

      expect(items.map((i) => i.id)).toEqual(['00000010-0000-4000-8001-000000000000', '00000011-0000-4000-8001-000000000000', '00000012-0000-4000-8001-000000000000', '00000013-0000-4000-8001-000000000000', '00000014-0000-4000-8001-000000000000', '00000015-0000-4000-8001-000000000000']);
      expect(items[0]).toMatchObject({ inUse: true, isAttached: true, disabledReason: '' });
      expect(items[1]?.disabledReason).toBe(SWARM_REASON('SwarmBot'));
      expect(items[2]?.disabledReason).toBe(NESTING_REASON('DeepBot', 6));
      expect(items[3]?.disabledReason).toBe(INTERRUPT_REASON('InterruptPipe'));
      expect(items[4]?.disabledReason).toBe(DUPLICATE_APPLICATION_NAME_REASON('PinnedAgent'));
      expect(items[5]?.disabledReason).toBe('');
    });
  });

  // Issue 3998: the type catalogue's worker verdict, applied to pipeline picker rows.
  describe('markUnavailableToolkitItems / attachmentUnavailableReason', () => {
    const catalogue = {
      wikis_query: { metadata: { hidden: true, unavailable: true, unavailable_reason: 'Not on this worker.' } },
      github: { metadata: { label: 'GitHub' } },
    };
    const items = buildToolkitPickerItems({
      rows: [
        { id: '00000001-0000-4000-8001-000000000000', type: 'wikis_query', name: 'Docs wiki', toolkit_name: 'docs' },
        { id: '00000002-0000-4000-8001-000000000000', type: 'github', name: 'Repo', toolkit_name: 'repo' },
        { id: '00000003-0000-4000-8001-000000000000', type: 'wikis_query', name: 'Dup', toolkit_name: 'repo' },
      ],
    });

    const ready = { schemas: catalogue, pending: false };

    it('disables a row whose type is unavailable, keeps another reason, and gives a kept row a notice', () => {
      expect(markUnavailableToolkitItems(items, ready).map((item) => item.disabledReason)).toEqual([
        'Not on this worker.',
        '',
        DUPLICATE_NAME_REASON('repo'),
      ]);
      const kept = markUnavailableToolkitItems(items, ready, (item) => item.id === '00000001-0000-4000-8001-000000000000')[0];
      expect(kept).toMatchObject({ disabledReason: '', notice: 'Not on this worker.' });
    });

    it('offers no unpicked row while the catalogue is loading, and keeps a picked one', () => {
      const pending = markUnavailableToolkitItems(items, { schemas: undefined, pending: true }, (item) => item.id === '00000002-0000-4000-8001-000000000000');
      expect(pending.map((item) => item.disabledReason)).toEqual([
        'Checking whether this toolkit can run…',
        '',
        DUPLICATE_NAME_REASON('repo'),
      ]);
    });

    it('marks nothing when the catalogue read failed', () => {
      expect(markUnavailableToolkitItems(items, { schemas: undefined, pending: false }).map((item) => item.disabledReason)).toEqual(['', '', DUPLICATE_NAME_REASON('repo')]);
    });

    it('gives a toolkit or MCP attachment the reason, never an agent or pipeline', () => {
      expect(attachmentUnavailableReason(catalogue, 'toolkit', 'wikis_query')).toBe('Not on this worker.');
      expect(attachmentUnavailableReason(catalogue, 'mcp', 'wikis_query')).toBe('Not on this worker.');
      expect(attachmentUnavailableReason(catalogue, 'toolkit', 'github')).toBeUndefined();
      expect(attachmentUnavailableReason(catalogue, 'agent', 'wikis_query')).toBeUndefined();
      expect(attachmentUnavailableReason(catalogue, 'pipeline', 'wikis_query')).toBeUndefined();
    });
  });
});
