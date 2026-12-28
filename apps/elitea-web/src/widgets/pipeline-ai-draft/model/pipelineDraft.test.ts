import { describe, expect, it } from 'vitest';

import { pipelineDraft } from '../test/pipelineDraftFixtures';
import { needsSelection, pipelineDraftBody, pipelineDraftPath, readPipelineDraft, sha256Hex, WHOLE_PIPELINE_BUDGET_BYTES } from './pipelineDraft';

describe('the pipeline draft wire', () => {
  it('names the four routes of the contract', () => {
    expect(pipelineDraftPath('p', 'build', false)).toBe('/elitea_core/generate_pipeline_draft/prompt_lib/p');
    expect(pipelineDraftPath('p', 'build', true)).toBe('/elitea_core/generate_pipeline_draft_stream/prompt_lib/p');
    expect(pipelineDraftPath('p', 'edit', false)).toBe('/elitea_core/edit_pipeline_draft/prompt_lib/p');
    expect(pipelineDraftPath('p', 'edit', true)).toBe('/elitea_core/edit_pipeline_draft_stream/prompt_lib/p');
  });

  it('sends a build request as the description alone', () => {
    expect(pipelineDraftBody({ mode: 'build', description: '  a flow  ', selectedNodeIds: ['x'] })).toEqual({ user_description: 'a flow' });
  });

  it('sends an edit request as ids, a revision and the selection, never the pipeline', () => {
    const base = { applicationId: 'a', versionId: 'v', baseRevision: 'r' };
    expect(pipelineDraftBody({ mode: 'edit', description: 'd', base })).toEqual({ user_description: 'd', application_id: 'a', version_id: 'v', base_revision: 'r' });
    expect(pipelineDraftBody({ mode: 'edit', description: 'd', base, selectedNodeIds: ['n1', 'n2'] })).toMatchObject({ selected_node_ids: ['n1', 'n2'] });
  });

  it('hashes text as the server does (SHA-256 of the UTF-8 bytes, hex)', async () => {
    expect(await sha256Hex('abc')).toBe('ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad');
    expect(await sha256Hex('é')).toBe('4a99557e4033c3539de2eb65472017cad5f9557f7a0625a09f1c3f6e2ba69c4c');
  });

  it('asks for a selection from the size the server asks for it', () => {
    expect(needsSelection('x'.repeat(WHOLE_PIPELINE_BUDGET_BYTES))).toBe(false);
    expect(needsSelection('x'.repeat(WHOLE_PIPELINE_BUDGET_BYTES + 1))).toBe(true);
    // Bytes, not characters.
    expect(needsSelection('é'.repeat(WHOLE_PIPELINE_BUDGET_BYTES / 2 + 1))).toBe(true);
  });

  it('reads a draft whole or not at all', () => {
    expect(readPipelineDraft(pipelineDraft())?.reach).toEqual([]);
    expect(readPipelineDraft({ ...pipelineDraft(), reach: [{ id: 'x' }] })).toBeUndefined();
    expect(readPipelineDraft(null)).toBeUndefined();
  });
});
