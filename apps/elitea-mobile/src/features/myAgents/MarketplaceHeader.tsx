import type { ReactNode } from 'react';
import { StyleSheet, View } from 'react-native';

import { SegmentedControl } from '@/ui';

export type MarketplaceSource = 'public' | 'mine';

/** Above both lists of the Marketplace tab: the workspace pill, then which agents are shown. */
export function MarketplaceHeader({ source, onChange, children }: { source: MarketplaceSource; onChange: (source: MarketplaceSource) => void; children?: ReactNode }) {
  return (
    <>
      {children}
      <View style={styles.filter}>
        <SegmentedControl
          accessibilityLabel="Show"
          value={source}
          onChange={onChange}
          segments={[
            { value: 'public', label: 'Marketplace' },
            { value: 'mine', label: 'My agents' },
          ]}
        />
      </View>
    </>
  );
}

const styles = StyleSheet.create({ filter: { paddingHorizontal: 16, paddingBottom: 12 } });
