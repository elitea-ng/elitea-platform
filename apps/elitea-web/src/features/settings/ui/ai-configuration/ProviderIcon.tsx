import { memo, type ComponentType, type SVGProps } from 'react';

import DnsOutlinedIcon from '@mui/icons-material/DnsOutlined';

import { AmazonBedrockIcon } from '@/shared/ui/icons/amazon-bedrock-icon';
import { AzureIcon } from '@/shared/ui/icons/azure-icon';
import { ChromaIcon } from '@/shared/ui/icons/chroma-icon';
import { ClaudeIcon } from '@/shared/ui/icons/claude-icon';
import { DialIcon } from '@/shared/ui/icons/dial-icon';
import { GoogleIcon } from '@/shared/ui/icons/google-icon';
import { OllamaIcon } from '@/shared/ui/icons/ollama-icon';

/** The marks the app already has for these providers. A type with none (OpenAI, vLLM, a custom server) gets the neutral server mark. */
const MARKS: Readonly<Record<string, ComponentType<SVGProps<SVGSVGElement>>>> = {
  CLAUDE: ClaudeIcon,
  OLLAMA: OllamaIcon,
  AMAZON_BEDROCK: AmazonBedrockIcon,
  AMAZON: AmazonBedrockIcon,
  AZURE: AzureIcon,
  AI_DIAL: DialIcon,
  VERTEX_AI: GoogleIcon,
  CHROMA: ChromaIcon,
};

const SIZE = '1.25rem';

export const ProviderIcon = memo(({ iconType }: { iconType: string }) => {
  const Mark = MARKS[iconType];
  if (Mark === undefined) return <DnsOutlinedIcon sx={{ width: SIZE, height: SIZE }} />;
  return <Mark width={SIZE} height={SIZE} aria-hidden="true" />;
});

ProviderIcon.displayName = 'ProviderIcon';
