import { render, screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import { DiscoverySlot } from './DiscoverySlot';

describe('DiscoverySlot', () => {
  it('renders what the page supplied', () => {
    render(<DiscoverySlot render={() => <span>supplied</span>} />);
    expect(screen.getByText('supplied')).toBeInTheDocument();
  });

  it('renders nothing when the page supplied nothing', () => {
    const { container } = render(<DiscoverySlot render={undefined} />);
    expect(container).toBeEmptyDOMElement();
  });
});
