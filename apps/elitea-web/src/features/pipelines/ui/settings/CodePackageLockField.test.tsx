import type { ReactElement } from 'react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen } from '@testing-library/react';

import { buildFlowEditorContextValue } from '../../__tests__/testUtils';
import { FlowEditorContext } from '../../lib/flow-editor/flowEditorContext';
import type { YamlPipelineDocument } from '../../lib/flow-editor/helpers/pipelineFlow.types';
import { CodePackageLockField } from './CodePackageLockField';

afterEach(cleanup);

function documentWith(lock?: Record<string, string>): YamlPipelineDocument {
  return { nodes: [{ id: 'run', type: 'code', ...(lock ? { package_lock: lock } : {}) }] } as YamlPipelineDocument;
}

function field(document: YamlPipelineDocument, setYamlJsonObject = vi.fn()): ReactElement {
  return (
    <FlowEditorContext.Provider value={buildFlowEditorContextValue({ yamlJsonObject: document, setYamlJsonObject })}>
      <CodePackageLockField id="run" disabled={false} />
    </FlowEditorContext.Provider>
  );
}

describe('CodePackageLockField (#3493)', () => {
  it('writes a parsed lock on blur, and nothing for invalid text', () => {
    const setYamlJsonObject = vi.fn();
    render(field(documentWith(), setYamlJsonObject));
    const input = screen.getByRole('textbox');
    fireEvent.change(input, { target: { value: 'left-pad sha512-x' } });
    fireEvent.blur(input);
    expect(setYamlJsonObject).not.toHaveBeenCalled();
    fireEvent.change(input, { target: { value: 'is-number@7.0.0 sha512-x' } });
    fireEvent.blur(input);
    expect(setYamlJsonObject).toHaveBeenCalledTimes(1);
    const next = setYamlJsonObject.mock.calls[0]?.[0] as YamlPipelineDocument;
    expect(next.nodes?.[0]?.['package_lock']).toEqual({ 'is-number@7.0.0': 'sha512-x' });
  });

  it('shows a lock changed elsewhere and does not write the old one back', () => {
    const setYamlJsonObject = vi.fn();
    const view = render(field(documentWith({ 'a@1': 'sha512-old' }), setYamlJsonObject));
    expect(screen.getByRole('textbox')).toHaveValue('a@1 sha512-old');
    view.rerender(field(documentWith({ 'a@1': 'sha512-new' }), setYamlJsonObject));
    const input = screen.getByRole('textbox');
    expect(input).toHaveValue('a@1 sha512-new');
    fireEvent.blur(input);
    expect(setYamlJsonObject).not.toHaveBeenCalled();
  });
});
