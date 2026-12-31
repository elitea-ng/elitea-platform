import { act, render } from '@testing-library/react-native';
import { useEffect } from 'react';
import { Text } from 'react-native';

import { Markdown } from '@/features/markdown/Markdown';
import { SafeRenderer } from '@/features/markdown/SafeRenderer';
import { withStableKeys } from '@/features/markdown/stableKeys';

const mounts: string[] = [];
function Diagram({ source }: { source: string }) {
  useEffect(() => {
    mounts.push('mounted');
    return () => {
      mounts.push('removed');
    };
  }, []);
  return <Text>{source}</Text>;
}
const renderDiagram = (source: string, key: string) => <Diagram key={key} source={source} />;
const openLink = jest.fn();

describe('a growing answer', () => {
  beforeEach(() => jest.useFakeTimers());
  afterEach(() => jest.useRealTimers());

  it('keeps what is on screen: nothing before the end is drawn again', async () => {
    const start = '# Plan\n\n```mermaid\na-->b\n```\n\nFirst **words**';
    const view = await render(<Markdown value={start} openLink={openLink} renderDiagram={renderDiagram} streaming />);
    for (const more of [' of the text', ' of the text\n\n- one', ' of the text\n\n- one\n- two with `code`\n\n| a | b |\n|---|---|\n| 1 | 2 |']) {
      await act(async () => {
        await view.rerender(<Markdown value={start + more} openLink={openLink} renderDiagram={renderDiagram} streaming />);
      });
      await act(async () => {
        jest.advanceTimersByTime(1500);
      });
    }
    expect(view.getByText('code')).toBeTruthy();
    expect(mounts).toEqual(['mounted']);
  });
});

describe('withStableKeys', () => {
  it('keys nodes by their place, also in the items of a list', () => {
    const renderer = new SafeRenderer();
    const tree = () => withStableKeys([renderer.paragraph([renderer.text('a')]), renderer.list(false, [renderer.listItem([renderer.text('b')])])]);
    expect(JSON.stringify(tree())).toBe(JSON.stringify(tree()));
  });
});
