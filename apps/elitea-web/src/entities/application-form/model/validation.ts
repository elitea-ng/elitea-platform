import { z } from 'zod';

import { NAME_MAX_LENGTH } from '@elitea/client-core/limits';

import { MAX_DESCRIPTION_LENGTH, MAX_NAME_LENGTH } from '@/shared/lib/limits';
import { exceedsLimit } from '@/shared/lib/textLimits';

/**
 * `applicationCreationSchema` — ported from
 * `apps/elitea-ui/src/pages/Applications/Components/Applications/ApplicationCreationValidateSchema.js`
 * (Wave-2 promotion pass; see the `entities/application-form` module doc in
 * `index.ts` for why this lives in its own slice rather than
 * `entities/application`).
 *
 * The baseline used `yup` (no longer a dependency of this app — see
 * `package.json`); this is a faithful `zod` re-expression of the exact same
 * validation rules, not a redesign:
 *  1. `name` is required (non-blank).
 *  2. `description` is required (non-blank) for an agent. A pipeline's
 *     description is optional (issue 3548), as in the reference's own
 *     pipeline schema (`pipelineValidationSchema.validation.js`, EL-7154) and
 *     on the server (`ApplicationCreateRequest.description` has a length cap
 *     only). Both schemas keep the length cap.
 *  3. Each `version_details.conversation_starters[]` entry must be either
 *     absent (`undefined`/`null`) or a non-blank string — the baseline's own
 *     test predicate, `value === undefined || value === null ||
 *     value.trim().length > 0`, reproduced verbatim via `.refine` (not
 *     `.trim().min(1)`, which would also silently coerce/transform the
 *     value — this schema only validates, exactly like the baseline).
 *  4. Version tags are strings. Zod removes undeclared object keys before
 *     the submit callback, so the field must be part of this schema or a
 *     visible tag edit is silently lost on Save.
 */
const conversationStarterEntrySchema = z
  .string()
  .nullable()
  .optional()
  .refine((value) => value === undefined || value === null || value.trim().length > 0, {
    message: 'Chat starter cannot be empty',
  });

const descriptionLengthRule = (value: string) => !exceedsLimit(value, MAX_DESCRIPTION_LENGTH);
const descriptionLengthMessage = `Description must be ${MAX_DESCRIPTION_LENGTH} characters or fewer`;

function descriptionSchema(required: boolean) {
  const base = required ? z.string().min(1, 'Description is required') : z.string();
  return base.refine(descriptionLengthRule, descriptionLengthMessage);
}

function applicationSchema(nameMaxLength: number, descriptionRequired: boolean) {
  return z.object({
    // The limits count characters like the server does (issue 1968); the inputs do not cut, so this
    // is what blocks Save past them.
    name: z
      .string()
      .min(1, 'Name is required')
      .refine((value) => !exceedsLimit(value, nameMaxLength), `Name must be ${nameMaxLength} characters or fewer`),
    description: descriptionSchema(descriptionRequired),
    version_details: z
      .object({
        conversation_starters: z.array(conversationStarterEntrySchema).optional(),
        tags: z.array(z.string()).optional(),
      })
      .optional(),
  });
}

/** A new agent or pipeline: the web's stricter name cap ({@link MAX_NAME_LENGTH}). */
export const applicationCreationSchema = applicationSchema(MAX_NAME_LENGTH, true);

/**
 * An existing agent or pipeline: the server's name limit (128), not the create form's 32. Names
 * between the two are valid on the server (API, MCP, imports), and the edit page must still save
 * them (issue 1968).
 */
export const applicationEditSchema = applicationSchema(NAME_MAX_LENGTH, true);

/** A new pipeline: {@link applicationCreationSchema} with an optional description (issue 3548). */
export const pipelineCreationSchema = applicationSchema(MAX_NAME_LENGTH, false);

/** An existing pipeline: {@link applicationEditSchema} with an optional description (issue 3548). */
export const pipelineEditSchema = applicationSchema(NAME_MAX_LENGTH, false);

export type ApplicationCreationInput = z.infer<typeof applicationCreationSchema>;
