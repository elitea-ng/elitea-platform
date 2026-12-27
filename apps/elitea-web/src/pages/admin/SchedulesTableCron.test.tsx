/** A cron text stays on one line in the Schedule column (issue 4652). */
import { describe, expect, it } from 'vitest';
import { screen } from '@testing-library/react';

import { renderWithTheme } from '@/shared/ui/lib/testTheme';

import type { AdminRoutineRow } from './api/adminSchedulesApi';
import { SchedulesTable } from './SchedulesTable';

const ROW: AdminRoutineRow = {
  id: 'cleanup',
  owner: 'main',
  description: 'Cleans up',
  default_schedule: '* * * * *',
  schedule_override: null,
  schedule: '* * * * *',
  min_interval_seconds: 0,
  enabled: true,
  last_run_at: null,
  last_outcome: null,
  next_run_at: null,
} as AdminRoutineRow;

describe('SchedulesTable cron text', () => {
  it.each([
    ['text', undefined],
    ['editor link', () => undefined],
  ])('is not wrapped (%s)', (_name, onScheduleChange) => {
    renderWithTheme(
      <SchedulesTable
        rows={[ROW]}
        sort={{ field: 'id', direction: 'asc' } as never}
        onSort={() => undefined}
        onToggleEnabled={undefined}
        onScheduleChange={onScheduleChange}
        isSaving={false}
      />,
    );
    const cron = screen.getByText('* * * * *', { selector: 'p, button, span' });
    expect(getComputedStyle(cron).whiteSpace).toBe('nowrap');
  });
});
