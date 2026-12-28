// Every blueprint agent, imported and then SAVED once through the editor's
// real save mapping (issue 4110). The import tests stopped at the import, so
// an imported agent no Save could write went unnoticed: a still that is a
// drawn default (`avatar: default:owl`) was forwarded as a pack with no slot,
// which the server refuses ("the avatar pack needs a still"). Each version is
// stored the way the import stores it, loaded into the editor's fields
// (useEditApplicationVersionFields), and its save body must pass the
// generated schema and carry a pack only with a still, the server's rule.
import { readFileSync, readdirSync, statSync } from 'node:fs';
import { join } from 'node:path';

import { renderHook } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import { readImportFile } from '@/features/agent-lifecycle';
import type { ApplicationVersionDetail } from '@/shared/api/generated/model';
import { VersionWriteRequest } from '@/shared/api/generated/model/versionWriteRequest.zod';

import { toVersionSaveBody } from './editApplicationMappers';
import { useEditApplicationVersionFields } from './useEditApplicationVersionFields';

type Rec = Record<string, unknown>;

const BLUEPRINTS = join(import.meta.dirname, '../../../../../../blueprints');
// The tree holds 22 agent files today (9 agents, 13 team members; teams also name agents/ files).
const MIN_FILES = 22;

function agentFilesUnder(dir: string): string[] {
  return readdirSync(dir).flatMap((name) => {
    const path = join(dir, name);
    if (statSync(path).isDirectory()) return agentFilesUnder(path);
    return name.endsWith('.agent.md') ? [path] : [];
  });
}

/** The pack the import stores: the file's own (a drawn default), else one uploaded media url per avatar slot. */
function storedPack(version: Rec, avatars: readonly { versionKey: string; slot: string }[]): unknown {
  if (version['avatar_pack'] !== undefined) return version['avatar_pack'];
  const slots = avatars
    .filter((avatar) => avatar.versionKey === String(version['import_version_uuid']))
    .map((avatar, index): [string, { url: string }] => [avatar.slot, { url: `/api/v2/agent_media/00000001-0000-4000-8001-000000000000/${index.toString(16).padStart(64, 'a')}.webp` }]);
  return slots.length === 0 ? null : { schema: 'elitea.avatar_pack/v1', slots: Object.fromEntries(slots) };
}

const files = agentFilesUnder(BLUEPRINTS);

describe('every blueprint agent saves once after its import (issue 4110)', () => {
  it('finds the agent files', () => {
    expect(files.length).toBeGreaterThanOrEqual(MIN_FILES);
  });

  it.each(files.map((path) => [path.slice(BLUEPRINTS.length + 1), path]))('%s', async (_, path) => {
    const text = readFileSync(path, 'utf8');
    const result = await readImportFile(new File([text], path.split('/').pop() ?? 'a.agent.md', { type: 'text/markdown' }));
    const entry = result.document.applications?.[0] as Rec;
    const imported = ((entry['versions'] as Rec[] | undefined) ?? [])[0] ?? {};
    const stored = {
      ...imported,
      id: '1',
      application_id: '00000042-0000-4000-8001-000000000000',
      status: 'draft',
      avatar_pack: storedPack(imported, result.avatars ?? []),
    } as unknown as ApplicationVersionDetail;

    const { result: fields } = renderHook(() => useEditApplicationVersionFields(stored));
    const body = toVersionSaveBody(stored, [], fields.current.fields);

    expect(() => VersionWriteRequest.parse(body)).not.toThrow();
    if (body.avatar_pack !== undefined && body.avatar_pack !== null) {
      expect(body.avatar_pack.slots.still?.url, 'a saved pack needs a still').toBeTruthy();
    }
    if (typeof stored.avatar_pack === 'object' && stored.avatar_pack !== null) {
      expect(body.avatar_pack, 'the stored pack is forwarded').toBeDefined();
    }
  });
});
