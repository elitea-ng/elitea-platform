import { useLayoutEffect } from 'react';

import { FONT_FACE_STYLE_ATTRIBUTE, fontFaceStylesheet, resolveBrandPack } from '@/shared/brand';

/**
 * The font files of the brand pack, as `app/providers/BrandDocumentHead.tsx`
 * declares them in the app. Only while a foundation page is shown: the other
 * stories keep the fallback family they are drawn in.
 */
export function useBrandFonts(): void {
  useLayoutEffect(() => {
    const style = document.createElement('style');
    style.setAttribute(FONT_FACE_STYLE_ATTRIBUTE, '');
    style.textContent = fontFaceStylesheet(resolveBrandPack());
    document.head.append(style);
    return () => style.remove();
  }, []);
}
