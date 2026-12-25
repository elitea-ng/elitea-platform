import { describe, expect, it } from 'vitest';

import type { Participant } from '@/entities/participant';
import type { VersionSummary } from '@/entities/version';

import { buildVersionSettings } from './useChatBoxVersioning';

describe('buildVersionSettings', () => {
  const version: VersionSummary = {
    id: '00000202-0000-4000-8001-000000000000',
    name: 'v2',
    status: 'draft',
    agentType: 'pipeline',
    createdAt: '',
  };

  it('preserves agent_type from the newly selected version details', () => {
    const participant: Participant = {
      id: '901',
      entityName: 'application',
      entitySettings: { versionId: '00000201-0000-4000-8001-000000000000', agentType: 'agent', llmSettings: { temperature: 0.2 } },
    };

    const settings = buildVersionSettings(
      { variables: [{ name: 'x', value: '1' }], llm_settings: { temperature: 0.5 }, agent_type: 'pipeline' },
      version,
      participant,
    );

    expect(settings).toEqual({
      version_id: '00000202-0000-4000-8001-000000000000',
      variables: [{ name: 'x', value: '1' }],
      llm_settings: { temperature: 0.5 },
      agent_type: 'pipeline',
    });
  });

  it('falls back to participant entitySettings.agentType or agentType when versionDetails omits agent_type', () => {
    const withSettingsType: Participant = {
      id: '902',
      entityName: 'application',
      entitySettings: { versionId: '00000201-0000-4000-8001-000000000000', agentType: 'pipeline' },
    };
    expect(buildVersionSettings({}, version, withSettingsType)['agent_type']).toBe('pipeline');

    const withTopLevelType: Participant = {
      id: '903',
      entityName: 'application',
      agentType: 'agent',
    };
    expect(buildVersionSettings({}, version, withTopLevelType)['agent_type']).toBe('agent');
  });
});
