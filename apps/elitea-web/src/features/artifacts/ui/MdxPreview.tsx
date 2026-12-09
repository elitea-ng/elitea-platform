import type { ReactNode } from 'react';
import { useMemo } from 'react';

import Alert from '@mui/material/Alert';
import AlertTitle from '@mui/material/AlertTitle';
import Box from '@mui/material/Box';

import { t } from '@/shared/i18n';
import { DefaultMarkdown } from '@/shared/ui/DefaultMarkdown';

import { mdxToSegments, type MdxCalloutTone } from '../lib/mdxPreview';

const CALLOUT_SEVERITY: Readonly<Record<MdxCalloutTone, 'info' | 'success' | 'warning' | 'error'>> = {
  note: 'info',
  info: 'info',
  tip: 'success',
  warning: 'warning',
  caution: 'error',
};

function calloutTitle(tone: MdxCalloutTone): string {
  switch (tone) {
    case 'note':
      return t('artifacts.preview.mdxNote', 'Note');
    case 'info':
      return t('artifacts.preview.mdxInfo', 'Info');
    case 'tip':
      return t('artifacts.preview.mdxTip', 'Tip');
    case 'warning':
      return t('artifacts.preview.mdxWarning', 'Warning');
    case 'caution':
      return t('artifacts.preview.mdxCaution', 'Caution');
  }
}

/**
 * An `.mdx` file shown as Markdown (issue 3379). The source goes through
 * `mdxToSegments`, a text transform: nothing in the file is evaluated,
 * compiled or run. Literal HTML is not rendered either (`renderHtml={false}`).
 */
export function MdxPreview({ content }: { readonly content: string }): ReactNode {
  const segments = useMemo(() => mdxToSegments(content), [content]);
  return (
    <Box
      data-testid="artifacts-mdx-preview"
      sx={{ display: 'flex', flexDirection: 'column', gap: 2 }}
    >
      {segments.map((segment, index) =>
        segment.kind === 'markdown' ? (
          <DefaultMarkdown
            key={index}
            markdown={segment.markdown}
            renderHtml={false}
          />
        ) : (
          <Alert
            key={index}
            role="note"
            severity={CALLOUT_SEVERITY[segment.tone]}
          >
            <AlertTitle>{calloutTitle(segment.tone)}</AlertTitle>
            <DefaultMarkdown
              markdown={segment.markdown}
              renderHtml={false}
            />
          </Alert>
        ),
      )}
    </Box>
  );
}
