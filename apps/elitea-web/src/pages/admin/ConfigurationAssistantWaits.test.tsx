/**
 * The note of the agentic administration section when the assistant panel is
 * switched on and the main switch is off: the panel cannot open then, and the
 * section says so beside the two switches (ADR-0064 section 4, issue 3831).
 */
import { describe, expect, it } from 'vitest';
import { render, screen } from '@testing-library/react';
import { ThemeProvider } from '@mui/material/styles';

import { DEFAULT_BRAND_PACK, DEFAULT_COLOR_SCHEME, buildEliteaTheme } from '@/shared/brand';

import { ConfigurationSectionPanel } from './ConfigurationSectionPanel';

const theme = buildEliteaTheme(DEFAULT_BRAND_PACK);

function show(id: string, values: Record<string, unknown>): void {
  render(
    <ThemeProvider theme={theme} defaultMode={DEFAULT_COLOR_SCHEME}>
      <ConfigurationSectionPanel
        section={{ id, title: 'Section', fields: [] }}
        values={values}
        status={undefined}
        disabled={false}
        sectionReadOnly={false}
        onChange={() => undefined}
      />
    </ThemeProvider>,
  );
}

describe('the assistant waits for the main switch', () => {
  it('says so when the assistant is on and agentic administration is off', () => {
    show('agentic_administration', { assistant_enabled: true, enabled: false });
    expect(screen.getByTestId('admin-configuration-assistant-waits')).toHaveTextContent('stays closed while agentic administration is off');
  });

  it('says so when the main switch was never saved', () => {
    show('agentic_administration', { assistant_enabled: true });
    expect(screen.getByTestId('admin-configuration-assistant-waits')).toBeInTheDocument();
  });

  it.each([
    ['both are on', { assistant_enabled: true, enabled: true }],
    ['the assistant is off', { assistant_enabled: false, enabled: false }],
  ])('says nothing when %s', (_name, values) => {
    show('agentic_administration', values);
    expect(screen.queryByTestId('admin-configuration-assistant-waits')).toBeNull();
  });

  it('says nothing in another section', () => {
    show('guardrails', { assistant_enabled: true });
    expect(screen.queryByTestId('admin-configuration-assistant-waits')).toBeNull();
  });
});
