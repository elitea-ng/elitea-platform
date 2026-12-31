import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';
import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect, within } from 'storybook/test';

import { ToolIcon } from '../icons/tool-icon';
import { ToolkitTypeIcon, toolkitTypeIconComponent } from '.';

/** The types with a glyph of their own. The part keeps its map private, so this list is by hand: add a new type here too. */
const types = [
  'ado',
  'ado_boards',
  'ado_plans',
  'ado_repos',
  'ado_wiki',
  'agent',
  'ai_dial',
  'amazon_bedrock',
  'application',
  'artifact',
  'azure_open_ai',
  'bitbucket',
  'browser',
  'chroma',
  'confluence',
  'custom',
  'embedding_model',
  'figma',
  'github',
  'gitlab',
  'gitlab_org',
  'google_places',
  'jira',
  'llm_model',
  'mcp',
  'memory',
  'ollama',
  'open_api',
  'openapi',
  'pipeline',
  'postman',
  'pptx',
  'qtest',
  'rally',
  'report_portal',
  'salesforce',
  'service_now',
  'sharepoint',
  'slack',
  'sonar',
  'sql',
  'teams',
  'testio',
  'testrail',
  'vertex_ai',
  'xray_cloud',
  'zephyr',
  'zephyr_enterprise',
  'zephyr_essential',
  'zephyr_scale',
  'zephyr_squad',
] as const;

const meta = {
  title: 'shared/ui/ToolkitTypeIcon',
  component: ToolkitTypeIcon,
  parameters: { a11y: { test: 'error' } },
  args: { type: 'github' },
} satisfies Meta<typeof ToolkitTypeIcon>;

export default meta;
type Story = StoryObj<typeof meta>;

/** Decoration: the name of the type stands next to it. */
export const Default: Story = {
  play: async ({ canvasElement }) => {
    await expect(canvasElement.querySelector('svg')).toHaveAttribute('aria-hidden', 'true');
  },
};

/** A type without a glyph of its own gets the generic tool. */
export const UnknownType: Story = {
  args: { type: 'a_type_of_tomorrow' },
  play: async ({ canvasElement, args }) => {
    await expect(toolkitTypeIconComponent(args.type)).toBe(ToolIcon);
    await expect(canvasElement.querySelector('svg')).toBeInTheDocument();
  },
};

export const AllTypes: Story = {
  render: () => (
    <Box
      component="ul"
      sx={{
        display: 'grid',
        gridTemplateColumns: 'repeat(auto-fill, minmax(10rem, 1fr))',
        gap: 2,
        listStyle: 'none',
        p: 0,
      }}
    >
      {types.map((type) => (
        <Box
          component="li"
          key={type}
          sx={{ display: 'flex', alignItems: 'center', gap: 1, '& svg': { width: '1.25rem', height: '1.25rem' } }}
        >
          <ToolkitTypeIcon type={type} />
          <Typography variant="bodySmall">{type}</Typography>
        </Box>
      ))}
    </Box>
  ),
  play: async ({ canvasElement }) => {
    await expect(within(canvasElement).getAllByRole('listitem')).toHaveLength(types.length);
    for (const type of types) await expect(toolkitTypeIconComponent(type), type).not.toBe(ToolIcon);
  },
};
