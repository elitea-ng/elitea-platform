import { createContext, useContext } from 'react';

import { OPEN_IMAGE_POLICY, type ImagePolicy } from './imagePolicy';

/**
 * The image host policy the markdown components below apply (ADR-0058
 * E3.11b). `shared/ui` cannot read the platform settings (a `features`
 * concern), so the app shell provides the policy here
 * (`app/ImagePolicyBoundary.tsx`) and `DefaultMarkdown`, the one sanitising
 * boundary of `Markdown` and `Token`, reads it. With no provider the policy is
 * `open`: stories, tests and the other entries render every image as before.
 */
const ImagePolicyContext = createContext<ImagePolicy>(OPEN_IMAGE_POLICY);

export const ImagePolicyProvider = ImagePolicyContext.Provider;

export function useImagePolicy(): ImagePolicy {
  return useContext(ImagePolicyContext);
}
