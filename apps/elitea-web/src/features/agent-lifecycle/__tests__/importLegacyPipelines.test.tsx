/**
 * Issue 2930: Import converts a pipeline exported from the legacy platform,
 * shows what it changed before anything is written, and refuses a pipeline
 * it cannot convert safely.
 */
import { screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { load } from 'js-yaml';
import { describe, expect, it, vi } from 'vitest';

import { ISSUE_2930_IMPORT } from '@/shared/lib/legacyPipelineYaml.fixtures';

import type { EntityExportDocument } from '../api/lifecycleApi';
import { convertLegacyPipelines } from '../lib/importLegacyPipelines';
import type { ReadImportResult } from '../lib/importTypes';
import { ImportDialog } from '../ui/ImportDialog';
import { renderWithProviders } from './testUtils';

function pipelineExport(instructions: string): EntityExportDocument {
  return {
    ok: true,
    applications: [
      {
        entity: 'agents',
        import_uuid: 'p1',
        name: 'Summarise and translate',
        description: 'Exported from the legacy platform',
        versions: [{ name: 'base', import_version_uuid: 'p1-base', agent_type: 'pipeline', instructions }],
      },
    ],
    toolkits: [],
    skills: [],
  };
}

function instructionsOf(document: EntityExportDocument): string {
  const [entry] = document.applications as [{ versions: [{ instructions: string }] }];
  return entry.versions[0].instructions;
}

const pending = (document: EntityExportDocument): ReadImportResult => ({ document, skipped: [] });

describe('convertLegacyPipelines', () => {
  it('converts the pipeline version and reports it by name', () => {
    const result = convertLegacyPipelines(pipelineExport(ISSUE_2930_IMPORT));
    const yaml = load(instructionsOf(result.document)) as { entry_point: string; nodes: { id: string }[] };
    expect(yaml.entry_point).toBe('LLM1');
    expect(yaml.nodes.map((node) => node.id)).toEqual(['LLM1', 'LLM2']);
    expect(result.reports).toHaveLength(1);
    expect(result.reports[0]?.name).toBe('Summarise and translate');
    expect(result.blocked).toBe(false);
  });

  it('leaves agents and native pipelines exactly as they are', () => {
    const native = pipelineExport('entry_point: LLM_1\nnodes:\n  - id: LLM_1\n    type: llm\n');
    const result = convertLegacyPipelines(native);
    expect(instructionsOf(result.document)).toBe(instructionsOf(native));
    expect(result.reports).toEqual([]);
  });

  it('blocks a pipeline it cannot convert safely', () => {
    const result = convertLegacyPipelines(pipelineExport('nodes:\n  - id: LLM 1\n    type: llm\n  - id: LLM1\n    type: llm\n'));
    expect(result.blocked).toBe(true);
  });
});

describe('ImportDialog with a legacy pipeline (issue 2930)', () => {
  it('shows the conversion before the write, and imports the converted YAML', async () => {
    const user = userEvent.setup();
    const onImport = vi.fn().mockResolvedValue({ status: 201, result: {} });
    renderWithProviders(<ImportDialog pending={pending(pipelineExport(ISSUE_2930_IMPORT))} isImporting={false} onImport={onImport} onClose={vi.fn()} testIdPrefix="pipelines" />);

    const notice = await screen.findByTestId('pipelines-import-legacy');
    expect(notice).toHaveTextContent('Node "LLM 1" is now "LLM1"');
    expect(notice).toHaveTextContent('it now starts at the first node, "LLM1"');
    expect(notice).toHaveTextContent('State variable "result" is reserved by the runtime');
    expect(onImport).not.toHaveBeenCalled();

    await user.click(screen.getByTestId('pipelines-import-confirm'));

    const [request] = onImport.mock.calls[0] as [{ document: EntityExportDocument }];
    const sent = request.document;
    expect(instructionsOf(sent)).toContain('- id: LLM1');
    expect(instructionsOf(sent)).not.toContain('LLM 1');
  });

  it('names the node that blocks the import and keeps Import disabled', async () => {
    const onImport = vi.fn();
    renderWithProviders(
      <ImportDialog
        pending={pending(pipelineExport('nodes:\n  - id: LLM 1\n    type: llm\n  - id: LLM1\n    type: llm\n'))}
        isImporting={false}
        onImport={onImport}
        onClose={vi.fn()}
        testIdPrefix="pipelines"
      />,
    );

    expect(await screen.findByTestId('pipelines-import-legacy')).toHaveTextContent('nodes "LLM 1" and "LLM1" would both become "LLM1"');
    expect(screen.getByTestId('pipelines-import-confirm')).toBeDisabled();
  });
});
