/**
 * How to call this project: its OpenAI-compatible address, the server address
 * and the project id, followed by ready-made samples for the chosen model.
 *
 * One component with one prop, so any page can host it: General hosts it inline (anchor `connection`);
 * AI Providers only links to it.
 */
import type { ReactNode } from 'react';

import Box from '@mui/material/Box';

import { getConfig } from '@/shared/config';

import OpenAITemplate from './OpenAITemplate';
import ProjectAIConfiguration from './ProjectAIConfiguration';

export interface ProjectConnectionPanelProps {
  readonly projectId: string;
}

/** The server address the browser was configured with; empty when the configuration is missing. */
export function useUserApiUrl(): string {
  const result = getConfig();
  return result.status === 'ok' ? result.config.vite_server_url : '';
}

export function ProjectConnectionPanel({ projectId }: ProjectConnectionPanelProps): ReactNode {
  const userApiUrl = useUserApiUrl();
  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', height: '100%', minHeight: 0 }} id="connection" data-testid="project-connection-panel">
      <ProjectAIConfiguration userApiUrl={userApiUrl} projectId={projectId} />
      <OpenAITemplate projectId={projectId} />
    </Box>
  );
}
