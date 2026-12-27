import type { ReactNode } from 'react';
import Box from '@mui/material/Box';
import Stack from '@mui/material/Stack';
import { t } from '@/shared/i18n';
import { BasicAccordion } from '@/shared/ui/BasicAccordion';
import { extensionNumberText, extensionRecord, extensionText, patchExtensionRecord } from '../../../lib/graphExtensions.helpers';
import { SHAPING_LIMITS, shapingLimitKeys, type ExtensionSettingsProps } from '../../../lib/graphExtensions.types';
import { ExtensionField } from './ExtensionFields';
import { extensionLimitLabel } from './valueLabels';

export function ExtensionLimits({ node, disabled, change, remove }: ExtensionSettingsProps): ReactNode {
  const limits = extensionRecord(node['limits']);
  return <Box className="nodrag nopan nowheel">
    <BasicAccordion
      defaultExpanded={false}
      uppercase={false}
      items={[{
        title: t('pipelines.graphExtensions.limits', 'Processing limits'),
        content: <Stack spacing={2}>
          {shapingLimitKeys(extensionText(node['type'])).map((key) => [key, SHAPING_LIMITS[key as keyof typeof SHAPING_LIMITS]] as const).map(([key, maximum]) => <ExtensionField key={key}
            label={extensionLimitLabel(key)} value={extensionNumberText(limits[key])} disabled={disabled} number
            help={t('pipelines.graphExtensions.limitCeiling', 'Leave empty for {{maximum}}. A configured limit can only lower this ceiling.', { maximum })}
            change={(value) => {
              const next = patchExtensionRecord(limits, key, Number(value), value === '');
              if (Object.keys(next).length === 0) remove('limits');
              else change('limits', next);
            }} />)}
        </Stack>,
      }]}
    />
  </Box>;
}
