import { render, screen } from '@testing-library/react-native';

import { WorkspacePill } from '@/features/workspaces/WorkspacePill';
import { WorkspaceTitle } from '@/features/workspaces/WorkspaceTitle';

let mockCount = 1;
jest.mock('expo-router', () => ({ router: { push: jest.fn() } }));
jest.mock('@/theme/brandStore', () => ({ useBrandTheme: () => null }));
jest.mock('@/theme/brandFonts', () => ({ useBrandFontFamily: () => undefined }));
jest.mock('@/state/workspaceList', () => ({ useWorkspaceList: () => Array.from({ length: mockCount }, () => ({})) }));
jest.mock('@/features/workspaces/activeWorkspace', () => ({
  useActiveWorkspace: () => ({ origin: 'https://acme.example.com', name: 'Acme', logoMark: null, brand: null }),
}));

describe('the workspace in the headers', () => {
  it('is left out with one workspace', async () => {
    mockCount = 1;
    await render(
      <>
        <WorkspaceTitle title="Notifications" />
        <WorkspacePill />
      </>,
    );
    expect(screen.getByRole('header', { name: 'Notifications' })).toBeTruthy();
    expect(screen.queryByText('acme.example.com')).toBeNull();
  });

  it('names the host, as a title and not a button, with two', async () => {
    mockCount = 2;
    await render(<WorkspaceTitle title="Notifications" />);
    expect(screen.getByRole('header', { name: 'Notifications. Workspace acme.example.com' })).toBeTruthy();
    expect(screen.queryByRole('button')).toBeNull();
    await render(<WorkspacePill />);
    expect(screen.getByRole('button', { name: /acme\.example\.com/ })).toBeTruthy();
  });
});
