import { act, fireEvent, render, screen } from '@testing-library/react-native';
import { Text } from 'react-native';

import { SwipeActions, type RowAction } from '@/components/SwipeActions';

jest.mock('@/theme/brandStore', () => ({ useBrandTheme: () => null }));
jest.mock('@/theme/brandFonts', () => ({ useBrandFontFamily: () => undefined }));

const WIDTH = 400;
const action = (name: string, run: RowAction['run'] = jest.fn(async () => false)): RowAction => ({ name, label: name, icon: 'archive', run });

/** A finger drag of `dx` on the row, as the responder system reports it. */
async function drag(dx: number) {
  let row = screen.getByText('Row').parent;
  while (row && !row.props.onResponderMove) row = row.parent;
  const handlers = row!.props as Record<string, (event: unknown) => void>;
  const at = (x: number, previous: number, time: number) => ({
    nativeEvent: { touches: [{}], changedTouches: [{}] },
    touches: [{}],
    touchHistory: {
      numberActiveTouches: 1,
      indexOfSingleActiveTouch: 0,
      mostRecentTimeStamp: time,
      touchBank: [
        { touchActive: true, startPageX: 300, startPageY: 0, startTimeStamp: 0, currentPageX: x, currentPageY: 0, currentTimeStamp: time, previousPageX: previous, previousPageY: 0, previousTimeStamp: time - 1000 },
      ],
    },
  });
  // Slow enough that no step is a fling.
  await act(async () => {
    handlers.onStartShouldSetResponderCapture(at(300, 300, 1000));
    handlers.onResponderGrant(at(300, 300, 1000));
    handlers.onResponderMove(at(300 + dx, 300, 2000));
    handlers.onResponderRelease(at(300 + dx, 300 + dx, 3000));
  });
  await act(async () => jest.advanceTimersByTime(1000));
}

const button = (name: string) => screen.queryByTestId(`swipe-${name}`, { includeHiddenElements: true });

describe('SwipeActions with Archive and Delete', () => {
  beforeEach(() => jest.useFakeTimers());
  afterEach(() => jest.useRealTimers());

  async function setup() {
    const archive = action('archive');
    const remove = action('delete');
    await render(
      <SwipeActions testID="row" trailingPrimary={archive} trailing={remove}>
        {() => <Text>Row</Text>}
      </SwipeActions>,
    );
    await fireEvent(screen.getByTestId('row'), 'layout', { nativeEvent: { layout: { width: WIDTH, height: 60, x: 0, y: 0 } } });
    return { archive, remove };
  }

  it('a short swipe opens the two buttons and runs nothing; a tap on the row closes them', async () => {
    const { archive, remove } = await setup();
    await drag(-120);
    expect(archive.run).not.toHaveBeenCalled();
    expect(remove.run).not.toHaveBeenCalled();
    await fireEvent(screen.getByTestId('swipe-close'), 'responderGrant');
    expect(screen.queryByTestId('swipe-close')).toBeNull();
  });

  it('an open row runs the button that is tapped', async () => {
    const { archive, remove } = await setup();
    await drag(-120);
    await fireEvent.press(button('delete')!);
    expect(remove.run).toHaveBeenCalledTimes(1);
    expect(archive.run).not.toHaveBeenCalled();
  });

  it('a full swipe archives and never deletes', async () => {
    const { archive, remove } = await setup();
    await drag(-300);
    expect(archive.run).toHaveBeenCalledTimes(1);
    expect(remove.run).not.toHaveBeenCalled();
  });

  it('a very short swipe does nothing', async () => {
    await setup();
    await drag(-40);
    expect(screen.queryByTestId('swipe-close')).toBeNull();
  });
});
