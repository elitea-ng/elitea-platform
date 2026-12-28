import { describe, expect, it } from 'vitest';

import { renderWithTheme } from '@/shared/ui/lib/testTheme';

import { GUIDE_SECTIONS } from '../lib/constants';
import { AnalyticsGuide } from './AnalyticsGuide';

describe('AnalyticsGuide', () => {
  it('renders every baseline section title', () => {
    const { getByText } = renderWithTheme(<AnalyticsGuide />);
    for (const section of GUIDE_SECTIONS) {
      expect(getByText(section.title)).toBeInTheDocument();
    }
  });

  it('renders a metric with both calculation and source rows', () => {
    const { getAllByText } = renderWithTheme(<AnalyticsGuide />);
    expect(getAllByText('Calculation:').length).toBeGreaterThan(0);
    expect(getAllByText('Data source:').length).toBeGreaterThan(0);
  });

  it('paints titles, names and row labels in the text role and the row values in the signal role', () => {
    const { getByText, getAllByText } = renderWithTheme(<AnalyticsGuide />);
    const colour = (element: Element | null | undefined) => getComputedStyle(element as Element).color;
    const label = getAllByText('Calculation:')[0];
    expect([colour(getByText(GUIDE_SECTIONS[0]?.title ?? '')), colour(getByText('TEAM')), colour(label)]).toEqual(
      Array(3).fill('var(--el-palette-role-text)'),
    );
    expect(colour(label?.nextElementSibling)).toBe('var(--el-palette-role-signal)');
  });

  it('renders a metric name and description verbatim (COPY parity)', () => {
    const { getByText, getAllByText } = renderWithTheme(<AnalyticsGuide />);
    expect(getByText('TEAM')).toBeInTheDocument();
    expect(getAllByText(/AI ACTIVE/).length).toBeGreaterThan(0);
  });
});
