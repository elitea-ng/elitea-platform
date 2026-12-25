/** Import file (4138), From chats & runs (4139) and Build with AI (4137), against a mocked server. */
import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { PERMISSIONS } from '@/shared/lib/permissions';
import { server } from '@/test/setup';

import { renderWithEvaluationProviders } from '../__tests__/testUtils';
import { EvaluationDatasetsView } from './EvaluationDatasetsView';
import { EvaluationLibraryView } from './EvaluationLibraryView';

const BASE = '/api/v2';
const CORE = `${BASE}/elitea_core`;
const CHAT_PERMISSIONS = ['models.chat.conversations.list', 'models.chat.messages.list'];
const DATASET_PERMISSIONS = [PERMISSIONS.evaluation.datasetRead, PERMISSIONS.evaluation.datasetUpdate];
const DIMENSION_PERMISSIONS = [PERMISSIONS.evaluation.dimensionRead, PERMISSIONS.evaluation.dimensionCreate];
const VERSIONS_GET = 'models.applications.versions.get';

const DATASET = {
  id: '00000005-0000-4000-8001-000000000000',
  uuid: 'd-5',
  name: 'Support answers',
  description: '',
  application_id: '00000042-0000-4000-8001-000000000000',
  is_shared: false,
  case_count: 0,
  active_case_count: 0,
};

function mockPermissions(names: readonly string[]): void {
  server.use(
    http.get(`${BASE}/auth/permissions/prompt_lib/:projectId`, () =>
      HttpResponse.json(names.map((name) => ({ name, enabled: true }))),
    ),
  );
}

/** A dataset whose cases the test can change between reads. */
function mockDataset(): { cases: unknown[] } {
  const state: { cases: unknown[] } = { cases: [] };
  server.use(
    http.get(`${CORE}/eval_datasets/prompt_lib/:projectId`, () => HttpResponse.json({ rows: [DATASET], total: 1 })),
    http.get(`${CORE}/eval_dataset/prompt_lib/:projectId/:datasetId`, () =>
      HttpResponse.json({ ...DATASET, cases: state.cases, cases_truncated: false }),
    ),
  );
  return state;
}

function storedCase(source: string) {
  return {
    id: '11',
    dataset_id: '00000005-0000-4000-8001-000000000000',
    input: 'Capital of Italy?',
    variables: {},
    expected_output: 'Rome',
    source_type: source,
    order_index: 0,
    excluded: false,
  };
}

async function openDataset(): Promise<void> {
  renderWithEvaluationProviders(<EvaluationDatasetsView projectId={'00000001-0000-4000-8001-000000000000'} applicationId={'00000042-0000-4000-8001-000000000000'} />);
  await userEvent.click(await screen.findByTestId('evaluation-dataset-row-00000005-0000-4000-8001-000000000000'));
}

beforeEach(() => configureGeneratedClient({ baseUrl: BASE }));
afterEach(() => resetGeneratedClient());

describe('Import file', () => {
  it('sends the file and shows the stored case with its source', async () => {
    mockPermissions(DATASET_PERMISSIONS);
    const state = mockDataset();
    let contentType: string | null = null;
    server.use(
      http.post(`${CORE}/eval_dataset_import/prompt_lib/00000001-0000-4000-8001-000000000000/00000005-0000-4000-8001-000000000000`, ({ request }) => {
        contentType = request.headers.get('content-type');
        state.cases = [storedCase('import')];
        return HttpResponse.json({ imported: 1, cases: state.cases }, { status: 201 });
      }),
    );
    await openDataset();
    await userEvent.click(await screen.findByTestId('dataset-import-open'));
    expect(screen.getByRole('button', { name: 'Import' })).toBeDisabled();
    await userEvent.upload(screen.getByTestId('dataset-import-input'), new File(['input\nq'], 'cases.csv', { type: 'text/csv' }));
    await userEvent.click(screen.getByRole('button', { name: 'Import' }));

    expect(await screen.findByTestId('dataset-case-source-11')).toHaveTextContent('Source: Import');
    // Not JSON: a FormData body with a JSON header has no boundary to parse.
    expect(contentType).toMatch(/^multipart\/form-data; boundary=/);
    await waitFor(() => expect(screen.queryByTestId('dataset-import-dialog')).not.toBeInTheDocument());
  });

  it('keeps the dialog open with the refusal that names the row', async () => {
    mockPermissions(DATASET_PERMISSIONS);
    mockDataset();
    server.use(
      http.post(`${CORE}/eval_dataset_import/prompt_lib/00000001-0000-4000-8001-000000000000/00000005-0000-4000-8001-000000000000`, () =>
        HttpResponse.json({ error: 'row 2 (line 3): input is required' }, { status: 400 }),
      ),
    );
    await openDataset();
    await userEvent.click(await screen.findByTestId('dataset-import-open'));
    await userEvent.upload(screen.getByTestId('dataset-import-input'), new File(['x'], 'cases.csv', { type: 'text/csv' }));
    await userEvent.click(screen.getByRole('button', { name: 'Import' }));
    expect(await screen.findByTestId('dataset-import-error')).toHaveTextContent('row 2 (line 3)');
  });
});

describe('From chats & runs', () => {
  const turn = (id: string, input: string) => ({
    message_id: id,
    conversation_id: 'c-1',
    conversation_name: 'Capitals',
    is_private: true,
    input,
    expected_output: 'Ottawa.',
    truncated: false,
    created_at: '2026-12-20T10:00:00Z',
  });
  const CHAT_ID = '0f8fad5b-d9cb-469f-a165-70867728950e';
  const RUN_ID = '7c9e6679-7425-40de-944b-e07fc1f90ae7';

  it('says who can read the copy, and sends the id of the selected answer and no text', async () => {
    mockPermissions([...DATASET_PERMISSIONS, ...CHAT_PERMISSIONS]);
    const state = mockDataset();
    let sent: unknown;
    server.use(
      http.get(`${CORE}/eval_case_sources/prompt_lib/00000001-0000-4000-8001-000000000000/00000042-0000-4000-8001-000000000000`, ({ request }) => {
        const isRuns = new URL(request.url).searchParams.get('kind') === 'runs';
        return HttpResponse.json({
          rows: [isRuns ? turn(RUN_ID, 'Test question') : turn(CHAT_ID, 'Capital of Canada?')],
          has_more: false,
        });
      }),
      http.post(`${CORE}/eval_dataset_promote/prompt_lib/00000001-0000-4000-8001-000000000000/00000005-0000-4000-8001-000000000000`, async ({ request }) => {
        sent = await request.json();
        state.cases = [storedCase('conversation')];
        return HttpResponse.json(storedCase('conversation'), { status: 201 });
      }),
    );
    await openDataset();
    await userEvent.click(await screen.findByTestId('dataset-turns-open'));

    const dialog = within(await screen.findByTestId('dataset-turns-dialog'));
    expect(dialog.getByTestId('dataset-turns-notice')).toHaveTextContent(/can read the copy, also when the chat is private/);
    const add = dialog.getByRole('button', { name: 'Add case' });
    expect(add).toBeDisabled();
    await userEvent.click(await dialog.findByRole('radio', { name: /Capital of Canada/ }));
    // The chat is private: the copy needs a confirmation of its own.
    expect(add).toBeDisabled();
    await userEvent.click(dialog.getByRole('checkbox', { name: /This chat is private/ }));
    expect(add).toBeEnabled();

    // The selection does not survive a change of the list.
    await userEvent.click(dialog.getByRole('tab', { name: 'History runs' }));
    const run = await dialog.findByRole('radio', { name: /Test question/ });
    expect(add).toBeDisabled();
    await userEvent.click(run);
    expect(add).toBeDisabled();
    await userEvent.click(dialog.getByRole('checkbox', { name: /This chat is private/ }));
    await userEvent.click(add);

    expect(await screen.findByTestId('dataset-case-source-11')).toHaveTextContent('Source: Chats');
    expect(sent).toEqual({ message_id: RUN_ID, confirm_private_copy: true });
  });

  it('is not offered to a person who may not read chats', async () => {
    mockPermissions([...DATASET_PERMISSIONS, 'models.chat.conversations.list']);
    mockDataset();
    await openDataset();
    expect(await screen.findByTestId('dataset-import-open')).toBeInTheDocument();
    expect(screen.queryByTestId('dataset-turns-open')).not.toBeInTheDocument();
  });

  it('offers neither control to a person who may only read datasets', async () => {
    mockPermissions([PERMISSIONS.evaluation.datasetRead, ...CHAT_PERMISSIONS]);
    mockDataset();
    await openDataset();
    expect(await screen.findByText(/No cases yet/)).toBeInTheDocument();
    expect(screen.queryByTestId('dataset-import-open')).not.toBeInTheDocument();
    expect(screen.queryByTestId('dataset-turns-open')).not.toBeInTheDocument();
  });
});

describe('Build with AI', () => {
  const draft = (name: string) => ({
    name,
    description: `Rubric of ${name}`,
    allowed_engines: ['ai'],
    scale_type: 'binary',
    scale_min: 0,
    scale_max: 1,
    polarity: 'higher_better',
    default_weight: 2,
    default_target: 1,
    default_target_operator: '>=',
  });

  function mockDrafts(): { posted: { name: string; tier: string; application_id: string | null }[]; request: unknown } {
    const state: ReturnType<typeof mockDrafts> = { posted: [], request: undefined };
    server.use(
      http.get(`${CORE}/eval_dimensions/prompt_lib/:projectId`, () => HttpResponse.json([])),
      http.post(`${CORE}/generate_eval_dimensions/prompt_lib/00000001-0000-4000-8001-000000000000`, async ({ request }) => {
        state.request = await request.json();
        return HttpResponse.json({
          dimensions: [draft('Reference line'), draft('Scope'), draft('Language')],
          dropped: 1,
          instructions_truncated: false,
        });
      }),
      http.post(`${CORE}/eval_dimensions/prompt_lib/:projectId`, async ({ request }) => {
        const input = (await request.json()) as (typeof state.posted)[number];
        state.posted.push(input);
        if (input.name === 'Scope' && state.posted.filter((row) => row.name === 'Scope').length === 1) {
          return HttpResponse.json({ error: 'a dimension with this name exists' }, { status: 409 });
        }
        return HttpResponse.json({ ...input, id: String(state.posted.length) }, { status: 201 });
      }),
    );
    return state;
  }

  async function generate(): Promise<void> {
    renderWithEvaluationProviders(<EvaluationLibraryView projectId={'00000001-0000-4000-8001-000000000000'} applicationId={'00000042-0000-4000-8001-000000000000'} applicationVersionId={'00000041-0000-4000-8001-000000000000'} />);
    await userEvent.click(await screen.findByTestId('build-dimensions-open'));
    await userEvent.click(screen.getByRole('button', { name: 'Generate' }));
    await screen.findByRole('checkbox', { name: 'Save Reference line' });
  }

  it('stores nothing until a selected draft is saved, and saves a refused one again alone', async () => {
    mockPermissions([...DIMENSION_PERMISSIONS, VERSIONS_GET]);
    const state = mockDrafts();
    await generate();
    expect(state.request).toEqual({ application_version_id: '00000041-0000-4000-8001-000000000000' });
    expect(state.posted).toEqual([]);
    expect(screen.getByText(/do not follow the dimension rules: 1/)).toBeInTheDocument();

    const save = screen.getByRole('button', { name: 'Save selected' });
    expect(save).toBeDisabled();
    await userEvent.click(screen.getByRole('checkbox', { name: 'Save Reference line' }));
    await userEvent.click(screen.getByRole('checkbox', { name: 'Save Scope' }));
    await userEvent.click(save);

    expect(await screen.findByText('a dimension with this name exists')).toBeInTheDocument();
    expect(state.posted.map((row) => row.name)).toEqual(['Reference line', 'Scope']);
    expect(state.posted[0]).toMatchObject({ tier: 'agent_adhoc', application_id: '00000042-0000-4000-8001-000000000000' });
    expect(screen.queryByRole('checkbox', { name: 'Save Reference line' })).not.toBeInTheDocument();

    await userEvent.click(screen.getByRole('button', { name: 'Save selected' }));
    await waitFor(() => expect(screen.queryByTestId('build-dimensions-dialog')).not.toBeInTheDocument());
    expect(state.posted.map((row) => row.name)).toEqual(['Reference line', 'Scope', 'Scope']);
  });

  it('shows the reason when no draft could be made', async () => {
    mockPermissions([...DIMENSION_PERMISSIONS, VERSIONS_GET]);
    mockDrafts();
    server.use(
      http.post(`${CORE}/generate_eval_dimensions/prompt_lib/00000001-0000-4000-8001-000000000000`, () =>
        HttpResponse.json({ error: 'the saved agent has no instructions to draft from' }, { status: 422 }),
      ),
    );
    renderWithEvaluationProviders(<EvaluationLibraryView projectId={'00000001-0000-4000-8001-000000000000'} applicationId={'00000042-0000-4000-8001-000000000000'} applicationVersionId={'00000041-0000-4000-8001-000000000000'} />);
    await userEvent.click(await screen.findByTestId('build-dimensions-open'));
    await userEvent.click(screen.getByRole('button', { name: 'Generate' }));
    expect(await screen.findByTestId('build-dimensions-error')).toHaveTextContent('no instructions');
  });

  it('is not offered without the read of agent versions', async () => {
    mockPermissions(DIMENSION_PERMISSIONS);
    mockDrafts();
    renderWithEvaluationProviders(<EvaluationLibraryView projectId={'00000001-0000-4000-8001-000000000000'} applicationId={'00000042-0000-4000-8001-000000000000'} applicationVersionId={'00000041-0000-4000-8001-000000000000'} />);
    expect(await screen.findByRole('button', { name: 'New dimension' })).toBeInTheDocument();
    expect(screen.queryByTestId('build-dimensions-open')).not.toBeInTheDocument();
  });
});
