import { Stack } from 'expo-router';

import { useDesign } from '@/design/DesignProvider';
import { untitledTabOptions } from '@/ui';

export default function DesignDiscoverLayout() {
  const design = useDesign();
  return (
    <Stack>
      <Stack.Screen name="index" options={{ title: 'Marketplace', ...untitledTabOptions(design) }} />
    </Stack>
  );
}
