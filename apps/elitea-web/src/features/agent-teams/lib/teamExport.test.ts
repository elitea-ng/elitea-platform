import { describe, expect, it } from 'vitest';

import { load as loadYaml } from 'js-yaml';
import JSZip from 'jszip';

import type { AgentTeam } from '@/shared/api/generated/model';

import { buildTeamZip, memberPaths, teamZipName } from './teamExport';

const team: AgentTeam = {
  id: '00000007-0000-4000-8001-000000000000',
  project_id: '00000022-0000-4000-8001-000000000000',
  name: 'Dev Team',
  description: 'Builds the platform',
  floor_policy: 'lead',
  lead_position: 2,
  members: [
    { application_id: '00000001-0000-4000-8001-000000000000', project_id: '00000022-0000-4000-8001-000000000000', version_id: '00000011-0000-4000-8001-000000000000', name: 'Dev Implementer' },
    { application_id: '00000002-0000-4000-8001-000000000000', project_id: '00000022-0000-4000-8001-000000000000', version_id: '00000012-0000-4000-8001-000000000000', name: 'Dev Coordinator' },
    { application_id: '00000003-0000-4000-8001-000000000000', project_id: '00000022-0000-4000-8001-000000000000', version_id: '00000013-0000-4000-8001-000000000000', name: 'Dev Implementer' },
  ],
  created_by: '00000001-0000-4000-8001-000000000000',
  created_at: '2026-11-24T00:00:00Z',
  updated_at: '2026-11-24T00:00:00Z',
};

describe('team export (issue 3010)', () => {
  it('gives every member its own file, even when two share a name', () => {
    expect(memberPaths(team)).toEqual([
      'members/dev-implementer.agent.md',
      'members/dev-coordinator.agent.md',
      'members/dev-implementer-2.agent.md',
    ]);
    expect(teamZipName(team)).toBe('dev-team.team.zip');
  });

  it('writes a team.yaml the import reads: roster order, lead and floor', async () => {
    const blob = await buildTeamZip(team, ['one', 'two', 'three']);
    const zip = await JSZip.loadAsync(await blob.arrayBuffer());
    const manifest = loadYaml((await zip.files['team.yaml']?.async('string')) ?? '') as Record<string, unknown>;
    expect(manifest).toEqual({
      schema: 'elitea.team/v1',
      kind: 'team',
      name: 'Dev Team',
      description: 'Builds the platform',
      floor_policy: 'lead',
      members: memberPaths(team),
      lead: 'members/dev-coordinator.agent.md',
    });
    expect(await zip.files['members/dev-coordinator.agent.md']?.async('string')).toBe('two');
  });

  it('leaves out the lead of an addressed team', async () => {
    const addressed = { ...team, floor_policy: 'addressed', lead_position: null };
    const zip = await JSZip.loadAsync(await (await buildTeamZip(addressed, ['a', 'b', 'c'])).arrayBuffer());
    const manifest = loadYaml((await zip.files['team.yaml']?.async('string')) ?? '') as Record<string, unknown>;
    expect(manifest['lead']).toBeUndefined();
    expect(manifest['floor_policy']).toBe('addressed');
  });

  it('merges a member exported as an .agent.zip: its markdown, its avatars under its slug, paths rewritten (issue 3137)', async () => {
    const member = new JSZip();
    member.file(
      'dev-coordinator.agent.md',
      '---\nname: Dev Coordinator\navatar:\n  still: avatars/still.webp\n---\nKeep avatars/still.webp in the body.\n',
    );
    member.file('avatars/still.webp', new Uint8Array([1, 2, 3]));
    const memberBytes = await member.generateAsync({ type: 'uint8array' });
    const zip = await JSZip.loadAsync(await (await buildTeamZip(team, ['one', memberBytes, 'three'])).arrayBuffer());
    const markdown = (await zip.files['members/dev-coordinator.agent.md']?.async('string')) ?? '';
    expect(markdown).toContain('still: avatars/dev-coordinator/still.webp');
    expect(markdown).toContain('Keep avatars/still.webp in the body.');
    expect(Array.from((await zip.files['avatars/dev-coordinator/still.webp']?.async('uint8array')) ?? [])).toEqual([1, 2, 3]);
    expect(zip.files['avatars/still.webp']).toBeUndefined();
  });

  it('keeps the member file itself when its zip also carries a nested pipeline whose name sorts first (#3464)', async () => {
    const member = new JSZip();
    member.file('dev-coordinator.agent.md', '---\nname: Dev Coordinator\nnested_pipelines:\n  - name: Alpha pipe\n---\nCoordinate.\n');
    member.file('alpha-pipe.pipeline.md', '---\nname: Alpha pipe\nagent_type: pipeline\n---\n');
    const memberBytes = await member.generateAsync({ type: 'uint8array' });
    const zip = await JSZip.loadAsync(await (await buildTeamZip(team, ['one', memberBytes, 'three'])).arrayBuffer());
    expect(await zip.files['members/dev-coordinator.agent.md']?.async('string')).toContain('name: Dev Coordinator');
  });

  it('keeps the member avatar, not the one of a nested pipeline with the same slot (#3464)', async () => {
    const member = new JSZip();
    member.file('dev-coordinator.agent.md', '---\nname: Dev Coordinator\navatar:\n  still: avatars/dev-coordinator/still.webp\n---\n');
    member.file('porter-pipe.pipeline.md', '---\nname: Porter pipe\navatar:\n  still: avatars/porter-pipe/still.webp\n---\n');
    member.file('avatars/dev-coordinator/still.webp', new Uint8Array([1]));
    member.file('avatars/porter-pipe/still.webp', new Uint8Array([2]));
    const memberBytes = await member.generateAsync({ type: 'uint8array' });
    const zip = await JSZip.loadAsync(await (await buildTeamZip(team, ['one', memberBytes, 'three'])).arrayBuffer());
    expect(Array.from((await zip.files['avatars/dev-coordinator/still.webp']?.async('uint8array')) ?? [])).toEqual([1]);
  });
});
