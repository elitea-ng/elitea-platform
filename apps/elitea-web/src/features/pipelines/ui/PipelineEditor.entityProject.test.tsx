/**
 * The beside-chat pipeline editor addresses the pipeline's OWN project (issue 3962). Ids are per project, so a
 * pipeline of the public project or of another project, read under the SELECTED project with its id, is a different
 * pipeline. The fixtures carry what the server sends: a numeric `entity_meta.project_id`, a numeric public project.
 */
import { waitFor } from '@testing-library/react';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { renderWithRouterAndProject } from '../__tests__/testUtils';
import { PipelineEditor, type PipelineEditorDeps, type PipelineEditorShellProps } from './PipelineEditor';

const SELECTED = '00000003-0000-4000-8001-000000000000';
let requests: string[];
let shell: PipelineEditorShellProps | undefined;

function deps(): PipelineEditorDeps {
  return {
    renderShell: (props) => {
      shell = props;
      return <div data-testid="shell">{props.children}</div>;
    },
  };
}

beforeEach(() => {
  configureGeneratedClient({ baseUrl: '/api/v2' });
  requests = [];
  shell = undefined;
  server.use(
    http.get('*/elitea_core/platform_settings/prompt_lib', () => HttpResponse.json({ public_project_id: '00000001-0000-4000-8001-000000000000' })),
    http.get('*/auth/permissions/prompt_lib/:projectId', () => HttpResponse.json([{ name: 'models.applications.application.update', enabled: true }])),
    http.get('*/elitea_core/version/prompt_lib/:projectId/:applicationId/:versionId', ({ request }) => {
      requests.push(new URL(request.url).pathname);
      return HttpResponse.json({ id: '00000003-0000-4000-8001-000000000000', application_id: '00000009-0000-4000-8001-000000000000', name: 'latest', status: 'draft', instructions: 'nodes: []' });
    }),
    http.get('*/elitea_core/public_application/prompt_lib/:applicationId', ({ request }) => {
      requests.push(new URL(request.url).pathname);
      return HttpResponse.json({ id: '00000009-0000-4000-8001-000000000000', version_details: { id: '00000003-0000-4000-8001-000000000000', name: 'latest', status: 'published', instructions: 'nodes: []' } });
    }),
  );
});

afterEach(() => {
  resetGeneratedClient();
});

function open(projectId: string | undefined) {
  const meta = { id: '00000009-0000-4000-8001-000000000000', ...(projectId === undefined ? {} : { project_id: projectId }) };
  return renderWithRouterAndProject(
    <PipelineEditor pipeline={{ id: '00000009-0000-4000-8001-000000000000', entity_meta: meta, entity_settings: { version_id: '00000003-0000-4000-8001-000000000000' } }} isVisible isCreateMode={false} deps={deps()} />,
    SELECTED,
  );
}

describe('PipelineEditor — the pipeline\'s own project', () => {
  it('reads a pipeline of another project in THAT project, never the selected one with its id', async () => {
    open('00000005-0000-4000-8001-000000000000');
    await waitFor(() => expect(requests.length).toBeGreaterThan(0));
    expect(requests).toEqual(['/api/v2/elitea_core/version/prompt_lib/00000005-0000-4000-8001-000000000000/00000009-0000-4000-8001-000000000000/00000003-0000-4000-8001-000000000000']);
    expect(shell?.isPublic).toBe(false);
  });

  it('reads a public pipeline through the public route and shows it read-only', async () => {
    open('00000001-0000-4000-8001-000000000000');
    await waitFor(() => expect(requests.length).toBeGreaterThan(0));
    expect(requests).toEqual(['/api/v2/elitea_core/public_application/prompt_lib/00000009-0000-4000-8001-000000000000']);
    await waitFor(() => expect(shell?.isPublic).toBe(true));
  });

  it('reads a pipeline that names no project in the conversation\'s own project, as the server does', async () => {
    open(undefined);
    await waitFor(() => expect(requests.length).toBeGreaterThan(0));
    expect(requests).toEqual(['/api/v2/elitea_core/version/prompt_lib/00000003-0000-4000-8001-000000000000/00000009-0000-4000-8001-000000000000/00000003-0000-4000-8001-000000000000']);
  });

  it('shows the error of a refused public read', async () => {
    server.use(http.get('*/elitea_core/public_application/prompt_lib/:applicationId', () => HttpResponse.json({ error: 'application not found' }, { status: 404 })));
    open('00000001-0000-4000-8001-000000000000');
    await waitFor(() => expect(shell?.error).toBeTruthy());
  });

  it('reads nothing, and offers nothing editable, until the server has said which project is public', async () => {
    server.use(http.get('*/elitea_core/platform_settings/prompt_lib', () => new Promise(() => undefined)));
    open('00000001-0000-4000-8001-000000000000');
    await new Promise((resolve) => setTimeout(resolve, 150));
    expect(requests).toEqual([]);
    expect(shell?.isPublic).toBe(true);
  });
});
