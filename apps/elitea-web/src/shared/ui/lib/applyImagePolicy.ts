import { t } from '@/shared/i18n';

import { imageAllowed, srcsetAddresses, srcsetAllowed, type ImagePolicy } from './imagePolicy';

/**
 * Applies the image host policy (`imagePolicy.ts`) to sanitised, inert markup,
 * in the same pass as the sanitiser (`sanitizeMarkdownHtml.ts`), so literal
 * HTML cannot get round it. Everything here that a browser fetches as an image
 * with no click is checked:
 *
 *  - `<img src>` and `<img srcset>`: an image that may not load becomes a link
 *    to its address, labelled with its alt text. The link opens in a new tab
 *    like every other markdown link and needs a click.
 *  - `<source srcset>` (inside `<picture>`): a source that may not load is
 *    removed, so the browser falls back to the `<img>`, which is checked above.
 *  - `<video poster>` and the legacy `background` attribute: dropped when they
 *    may not load.
 *
 * Inline `style` (CSS `background`), `svg` and `object` never reach here: the
 * sanitiser removes them. Audio and video sources are governed by the page's
 * own content security policy (`media-src`), which allows no remote host.
 *
 * The blocked address is only ever the target of the link: it is not logged.
 */
export function applyImagePolicy(root: HTMLElement, policy: ImagePolicy): void {
  if (policy.mode === 'open') return;
  for (const source of Array.from(root.querySelectorAll('source[srcset]'))) {
    if (!srcsetAllowed(source.getAttribute('srcset') ?? '', policy)) source.remove();
  }
  for (const element of Array.from(root.querySelectorAll('[poster]'))) {
    if (!imageAllowed(element.getAttribute('poster') ?? '', policy)) element.removeAttribute('poster');
  }
  for (const element of Array.from(root.querySelectorAll('[background]'))) {
    if (!imageAllowed(element.getAttribute('background') ?? '', policy)) element.removeAttribute('background');
  }
  for (const image of Array.from(root.querySelectorAll('img'))) {
    applyToImage(image, policy);
  }
}

function applyToImage(image: HTMLImageElement, policy: Extract<ImagePolicy, { mode: 'allowlist' }>): void {
  const srcset = image.getAttribute('srcset');
  const src = image.getAttribute('src') ?? '';
  const hasSrcset = srcset !== null && srcset.trim() !== '';
  const srcsetOk = !hasSrcset || srcsetAllowed(srcset, policy);
  // No src: the image is its srcset alone, which decides it.
  const srcOk = src === '' ? hasSrcset && srcsetOk : imageAllowed(src, policy);
  if (srcOk && srcsetOk) return;
  if (srcOk) {
    // The src may load and some srcset candidate may not: keep the image, drop the srcset.
    image.removeAttribute('srcset');
    return;
  }
  image.replaceWith(blockedImage(image, src !== '' ? src : (srcsetAddresses(srcset ?? '')[0] ?? ''), policy.origins[0]));
}

/** Only an http(s) address becomes a link; anything else is shown as its label. */
function isWebAddress(href: string, base: string | undefined): boolean {
  try {
    const { protocol } = new URL(href, base ?? 'about:blank');
    return protocol === 'https:' || protocol === 'http:';
  } catch {
    return false;
  }
}

/**
 * What takes a blocked image's place: a link to its address, labelled with its
 * alt text. Inside a link (a badge linked to a page) it is the label only, as
 * a span: anchors do not nest, and the outer link is the click target.
 */
function blockedImage(image: HTMLImageElement, href: string, base: string | undefined): HTMLElement {
  const doc = image.ownerDocument;
  const alt = (image.getAttribute('alt') ?? '').trim();
  const label = alt !== '' ? alt : t('shared.ui.markdown.blockedImage.label', 'Image');
  const title = t('shared.ui.markdown.blockedImage.title', 'This image is from a site your workspace does not load images from. Open it in a new tab.');
  if (image.closest('a') !== null || !isWebAddress(href, base)) {
    const span = doc.createElement('span');
    span.textContent = label;
    span.setAttribute('title', title);
    return span;
  }
  const link = doc.createElement('a');
  link.setAttribute('href', href);
  link.setAttribute('target', '_blank');
  link.setAttribute('rel', 'noopener noreferrer');
  link.setAttribute('title', title);
  link.textContent = label;
  return link;
}
