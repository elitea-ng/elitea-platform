import { t } from '@/shared/i18n';

/** The key of the model setting "Tools in requests" (ADR-0073) on the llm_model configuration. */
export const TOOLS_IN_REQUESTS_FIELD = 'tools_in_requests';

/**
 * The words of the model setting in the language of the person. The server's schema carries the English
 * title and description, and the two values (`automatic`, `send_all`); the words the person reads come
 * from the same texts for the platform model form and the project model form, so the two never say different things.
 */
export function toolsInRequestsText(): {
  readonly label: string;
  readonly description: string;
  readonly enumLabels: Readonly<Record<string, string>>;
} {
  return {
    label: t('pages.admin.platformModels.field.toolsInRequests', 'Tools in requests'),
    description: t(
      'pages.admin.platformModels.field.toolsInRequestsHelp',
      'Automatic sends a short list of the tools and the full description only when the agent needs it, which keeps requests small. Send all sends every description with every request to this model, for every agent that uses it. Choose it for a model that does not handle the short list well. It holds from the next run.',
    ),
    enumLabels: {
      automatic: t('pages.admin.platformModels.field.toolsInRequestsAutomatic', 'Automatic'),
      send_all: t('pages.admin.platformModels.field.toolsInRequestsSendAll', 'Send all'),
    },
  };
}
