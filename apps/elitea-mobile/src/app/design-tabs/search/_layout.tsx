import { Stack } from 'expo-router';

import { useDesign } from '@/design/DesignProvider';
import { largeTitleOptions } from '@/ui';

export default function DesignSearchLayout() {
  const design = useDesign();
  return (
    <Stack>
      <Stack.Screen name="index" options={{ title: 'Search', ...largeTitleOptions(design) }} />
    </Stack>
  );
}
