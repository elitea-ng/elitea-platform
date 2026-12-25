/**
 * Issue 4148: a suite leaves out a case with its check box, the count follows,
 * and what it leaves out of another dataset stays.
 */
import { useState } from 'react';

import { screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, expect, it } from 'vitest';

import type { EvalDataset } from '@/shared/api/generated/model';
import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { server } from '@/test/setup';

import { renderWithEvaluationProviders } from '../__tests__/testUtils';
import { SuiteCaseChoice } from './SuiteCaseChoice';

const BASE = '/api/v2';
const dataset = { id: '5', name: 'Capitals', description: '', application_id: null } as unknown as EvalDataset;

beforeEach(() => {
  configureGeneratedClient({ baseUrl: BASE });
  server.use(
    http.get(`${BASE}/elitea_core/eval_dataset/prompt_lib/:projectId/:datasetId`, () =>
      HttpResponse.json({
        ...dataset,
        cases: [
          { id: '11', input: 'France?', expected_output: null, excluded: false, order_index: 0 },
          { id: '12', input: 'Spain?', expected_output: null, excluded: false, order_index: 1 },
          { id: '13', input: 'Left out of every run', expected_output: null, excluded: true, order_index: 2 },
        ],
      }),
    ),
  );
});
afterEach(() => resetGeneratedClient());

function Harness({ onChange }: { readonly onChange: (next: string) => void }) {
  const [value, setValue] = useState('99');
  return (
    <SuiteCaseChoice
      projectId={'00000001-0000-4000-8001-000000000000'}
      datasets={[dataset]}
      excludedCases={value}
      disabled={false}
      onExcluded={(next) => {
        setValue(next);
        onChange(next);
      }}
    />
  );
}

it('leaves a case out with its check box and keeps the cases of other datasets', async () => {
  let last = '';
  renderWithEvaluationProviders(<Harness onChange={(next) => (last = next)} />);
  await userEvent.click(screen.getByRole('combobox', { name: 'Cases to run, by dataset' }));
  await userEvent.click(await screen.findByRole('option', { name: 'Capitals' }));
  expect(await screen.findByTestId('suite-cases-active')).toHaveTextContent('2 / 2 active');
  expect(screen.queryByTestId('suite-case-13')).toBeNull();

  await userEvent.click(screen.getByRole('checkbox', { name: 'Include case 12 in suite' }));
  expect(last).toBe('99, 12');
  expect(screen.getByTestId('suite-cases-active')).toHaveTextContent('1 / 2 active');

  await userEvent.click(screen.getByRole('checkbox', { name: 'Include case 12 in suite' }));
  expect(last).toBe('99');
});
