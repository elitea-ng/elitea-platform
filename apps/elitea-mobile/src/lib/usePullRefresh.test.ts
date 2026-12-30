import { act, renderHook } from '@testing-library/react-native';

import { usePullRefresh } from '@/lib/usePullRefresh';

describe('usePullRefresh', () => {
  it.each([['answers'], ['fails']])('spins from the pull until the refresh %s', async (how) => {
    let settle: () => void = () => {};
    const refetch = jest.fn(() => new Promise<void>((resolve, reject) => (settle = how === 'answers' ? resolve : () => reject(new Error('offline')))));
    const { result } = await renderHook(() => usePullRefresh(refetch));
    expect(result.current.refreshing).toBe(false);
    await act(async () => result.current.onRefresh());
    expect(result.current.refreshing).toBe(true);
    await act(async () => settle());
    expect(result.current.refreshing).toBe(false);
    expect(refetch).toHaveBeenCalledTimes(1);
  });
});
