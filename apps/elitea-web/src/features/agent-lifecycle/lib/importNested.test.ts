// #3464: an agent exported with its attached pipeline is a zip of both files,
// the agent's naming the pipeline under `nested_pipelines`. The import has to
// carry the pipeline AND re-link it to the agent, through the
// `type: application` toolkit entry the server resolves.
import { describe, expect, it } from 'vitest';

import JSZip from 'jszip';

import { readImportFile } from './importDocument';
import { summarizeImportDocument } from './importSummary';

type Rec = Record<string, unknown>;

const AGENT = `---
schema: elitea.agent/v1
name: QA5-porter
description: Moves parcels
agent_type: react
nested_pipelines:
  - name: qa5-porter-pipe
toolkits:
  - toolkit: repo
    type: github
---
You move parcels and quote Ref: MOV-ORIG.
`;

const PIPELINE = `---
schema: elitea.agent/v1
name: qa5-porter-pipe
description: The moves
agent_type: pipeline
entry_point: start
nodes:
  - id: start
    type: state_modifier
    transition: END
---
`;

async function zipFile(files: Record<string, string>, name = 'qa5-porter.agent.zip'): Promise<File> {
  const zip = new JSZip();
  for (const [path, content] of Object.entries(files)) zip.file(path, content);
  return new File([await zip.generateAsync({ type: 'blob' })], name, { type: 'application/zip' });
}

function byName(applications: readonly unknown[] | undefined, name: string): Rec {
  return ((applications ?? []) as Rec[]).find((entry) => entry['name'] === name) ?? {};
}

function firstVersion(entry: Rec): Rec {
  return ((entry['versions'] as Rec[] | undefined) ?? [])[0] ?? {};
}

describe('nested agents and pipelines (#3464)', () => {
  it('imports the attached pipeline and links it to the agent that uses it', async () => {
    const result = await readImportFile(await zipFile({ 'qa5-porter.agent.md': AGENT, 'qa5-porter-pipe.pipeline.md': PIPELINE }));
    const agent = byName(result.document.applications, 'QA5-porter');
    const pipeline = byName(result.document.applications, 'qa5-porter-pipe');
    expect(pipeline['entity']).toBe('pipelines');

    const links = ((result.document.toolkits ?? []) as Rec[]).filter((toolkit) => toolkit['type'] === 'application');
    expect(links).toHaveLength(1);
    const link = links[0] ?? {};
    expect(link['settings']).toEqual({
      import_uuid: pipeline['import_uuid'],
      import_version_uuid: firstVersion(pipeline)['import_version_uuid'],
    });
    const agentTools = firstVersion(agent)['tools'] as Rec[];
    expect(agentTools.map((tool) => tool['import_uuid'])).toContain(link['import_uuid']);
    expect(result.skipped).toEqual([]);
  });

  it('lists the pipeline in the preview and does not count the link as a toolkit', async () => {
    const result = await readImportFile(await zipFile({ 'qa5-porter.agent.md': AGENT, 'qa5-porter-pipe.pipeline.md': PIPELINE }));
    const summary = summarizeImportDocument(result.document, result.skipped);
    expect([...summary.names].sort()).toEqual(['QA5-porter', 'qa5-porter-pipe']);
    expect(summary.toolkitCount).toBe(1);
  });

  it('names an attached pipeline the file does not carry, and imports the agent without it', async () => {
    const result = await readImportFile(new File([AGENT], 'qa5-porter.agent.md', { type: 'text/markdown' }));
    expect(result.document.applications).toHaveLength(1);
    expect(((result.document.toolkits ?? []) as Rec[]).some((toolkit) => toolkit['type'] === 'application')).toBe(false);
    expect(result.skipped.join('\n')).toContain('QA5-porter: qa5-porter-pipe');
  });

  it('links each of two agents that use each other once, without looping', async () => {
    const cycleAgent = AGENT;
    const cyclePipeline = PIPELINE.replace('agent_type: pipeline', 'agent_type: pipeline\nnested_agents:\n  - name: QA5-porter');
    const result = await readImportFile(await zipFile({ 'qa5-porter.agent.md': cycleAgent, 'qa5-porter-pipe.pipeline.md': cyclePipeline }));
    expect(result.document.applications).toHaveLength(2);
    const links = ((result.document.toolkits ?? []) as Rec[]).filter((toolkit) => toolkit['type'] === 'application');
    expect(links.map((link) => String(link['name'])).sort()).toEqual(['QA5-porter', 'qa5-porter-pipe']);
  });

  it('says so when the version a block names is not in the file', async () => {
    const versioned = AGENT.replace('  - name: qa5-porter-pipe', '  - name: qa5-porter-pipe\n    version: v2');
    const result = await readImportFile(await zipFile({ 'qa5-porter.agent.md': versioned, 'qa5-porter-pipe.pipeline.md': PIPELINE }));
    expect(result.skipped.join('\n')).toContain('qa5-porter-pipe version v2');
    expect(((result.document.toolkits ?? []) as Rec[]).filter((toolkit) => toolkit['type'] === 'application')).toHaveLength(1);
  });

  it('links the pipeline, not an agent of the same name, for a nested_pipelines block', async () => {
    const sameNameAgent = AGENT.replace('name: QA5-porter', 'name: qa5-porter-pipe').replace(/nested_pipelines:\n  - name: qa5-porter-pipe\n/, '');
    const result = await readImportFile(
      await zipFile({ 'a-agent.agent.md': sameNameAgent, 'qa5-porter.agent.md': AGENT, 'qa5-porter-pipe.pipeline.md': PIPELINE }),
    );
    const pipeline = ((result.document.applications ?? []) as Rec[]).find((entry) => entry['entity'] === 'pipelines') ?? {};
    const link = ((result.document.toolkits ?? []) as Rec[]).find((toolkit) => toolkit['type'] === 'application') ?? {};
    expect((link['settings'] as Rec | undefined)?.['import_uuid']).toBe(pipeline['import_uuid']);
  });

  it('links the version a block names', async () => {
    const versioned = AGENT.replace('  - name: qa5-porter-pipe', '  - name: qa5-porter-pipe\n    version: v2');
    const second = PIPELINE.replace('agent_type: pipeline', 'version: v2\nagent_type: pipeline');
    const result = await readImportFile(
      await zipFile({ 'qa5-porter.agent.md': versioned, 'qa5-porter-pipe.pipeline.md': PIPELINE, 'qa5-porter-pipe.v2.pipeline.md': second }),
    );
    const pipeline = byName(result.document.applications, 'qa5-porter-pipe');
    const v2 = ((pipeline['versions'] as Rec[] | undefined) ?? []).find((version) => version['name'] === 'v2') ?? {};
    const link = ((result.document.toolkits ?? []) as Rec[]).find((toolkit) => toolkit['type'] === 'application') ?? {};
    expect((link['settings'] as Rec | undefined)?.['import_version_uuid']).toBe(v2['import_version_uuid']);
  });
});
