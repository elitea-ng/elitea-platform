import { describe, expect, it, vi } from 'vitest';

import type { Conversation } from '@/entities/conversation';

import type { ContextAction } from '../model/contextAction';
import { conversationActions, type ConversationRowActions, type RowAsks } from './conversationMenu';

const actions: ConversationRowActions = {
  open: vi.fn(),
  pin: vi.fn(),
  rename: vi.fn(),
  archive: vi.fn(),
  fork: vi.fn(),
  duplicate: vi.fn(),
  exportAs: vi.fn(),
  playback: vi.fn(),
  setPrivate: vi.fn(),
  remove: vi.fn(),
  canModify: () => true,
  canArchive: true,
  canChangeVisibility: true,
  folders: [],
  folderOf: () => null,
  moveToFolder: vi.fn(),
  canMoveToFolder: true,
  linkOf: () => null,
  copy: vi.fn(),
  canSaveAsTeam: false,
};
const asks: RowAsks = { rename: vi.fn(), move: vi.fn(), visibility: vi.fn(), shareByLink: vi.fn(), archive: vi.fn(), remove: vi.fn(), saveAsTeam: vi.fn() };

function exportEntries(conversation: Conversation): readonly ContextAction[] {
  const exportMenu = conversationActions(conversation, actions, asks).find((entry) => 'submenu' in entry && entry.label === 'Export');
  return exportMenu !== undefined && 'submenu' in exportMenu ? exportMenu.submenu : [];
}

describe('conversationActions: Export', () => {
  it('offers Markdown, JSON and the zip with attachments', () => {
    const entries = exportEntries({ id: '1', name: 'A', isPrivate: false });
    expect(entries.map((entry) => ('label' in entry ? entry.label : ''))).toEqual(['Markdown (.md)', 'JSON (.json)', 'Export with attachments (.zip)']);
  });

  it('disables the zip for a chat without attachments, and enables it for one with', () => {
    const zip = (conversation: Conversation) => exportEntries(conversation).find((entry) => 'id' in entry && entry.id === 'export-zip');
    expect(zip({ id: '1', name: 'A', isPrivate: false })).toMatchObject({ enabled: false });
    expect(zip({ id: '1', name: 'A', isPrivate: false, hasAttachments: true })).toMatchObject({ enabled: true });
  });

  it('asks for the zip format when chosen', () => {
    const conversation: Conversation = { id: '1', name: 'A', isPrivate: false, hasAttachments: true };
    const zip = exportEntries(conversation).find((entry) => 'id' in entry && entry.id === 'export-zip');
    if (zip === undefined || !('run' in zip)) throw new Error('no zip entry');
    zip.run();
    expect(actions.exportAs).toHaveBeenCalledWith(conversation, 'zip');
  });
});
