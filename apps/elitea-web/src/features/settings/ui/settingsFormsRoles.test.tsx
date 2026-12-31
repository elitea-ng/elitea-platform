/**
 * The forms of the personal settings take their spacing from the scale and
 * their colours from the theme roles (ADR-0062 stage 4): AI personality,
 * Memory, Preferences, Profile.
 */
import { screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { Formik } from 'formik';
import { HttpResponse, delay, http } from 'msw';
import type { ReactElement } from 'react';
import { afterEach, beforeEach, describe, it, vi } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';
import { SocketClientContext } from '@/shared/api/socket/client';
import { createTestSocketClient } from '@/shared/api/socket/testing';
import { server } from '@/test/setup';

import { PROJECT, expectBox, renderSettings, role } from '../__tests__/settingsRules';
import { PROFILE_INITIAL_VALUES } from '../lib/profile/profileUtils';
import { AIPersonalityFormContent } from './ai-personality/AIPersonalityFormContent';
import { serializeSettingsProfile, type SettingsProfileFormValues } from './ai-personality/settingsProfileForm';
import { LongTermMemoryFormDialog } from './memory/LongTermMemoryFormDialog';
import { LongTermMemoryManagement } from './memory/LongTermMemoryManagement';
import { MemoryFormContent } from './memory/MemoryFormContent';
import { PreferencesFormContent } from './preferences/PreferencesFormContent';
import { ProfileContextManagement } from './profile/ProfileContextManagement';
import { ProfileIdentity } from './profile/ProfileIdentity';

const MEMORY = '/api/v2/elitea_core';
const memory = { id: 'mem-1', project_id: PROJECT, content: 'Prefers short answers.', tags: ['style'], enabled: true, created_at: '2026-01-01T00:00:00Z', updated_at: '2026-01-01T00:00:00Z' };

const memories = (items: readonly unknown[]): ReturnType<typeof http.get> =>
  http.get(`${MEMORY}/memories/prompt_lib/:p`, () => HttpResponse.json({ items, total: items.length }));

/** What holds a label with its hint: the label itself is a row with a gap of its own. */
const aroundLabel = (text: string): Element | null | undefined => screen.getByText(text).parentElement?.parentElement;

function renderForm(form: ReactElement, values: Partial<SettingsProfileFormValues> = {}): void {
  renderSettings(
    <Formik<SettingsProfileFormValues> initialValues={{ ...serializeSettingsProfile(undefined), ...values }} onSubmit={() => undefined}>
      {form}
    </Formik>,
  );
}

beforeEach(() => {
  configureGeneratedClient({ baseUrl: '/api/v2' });
  server.use(
    http.get('/api/v2/auth/permissions/prompt_lib/:p', () =>
      HttpResponse.json([{ name: 'models.chat.conversation.details', enabled: true }, { name: 'models.chat.conversation.update', enabled: true }]),
    ),
    http.get('*/configurations/models/:p', () => HttpResponse.json({ total: 0, items: [], default_model_name: '', default_model_project_id: '' })),
    memories([memory]),
  );
});
afterEach(() => resetGeneratedClient());

describe('AI personality', () => {
  it('has the scale round the form, under the persona label and round the instructions', () => {
    renderForm(<AIPersonalityFormContent />, { persona: 'qa' });
    const instructions = screen.getByLabelText('User instructions');
    expectBox(screen.getByTestId('ai-personality-form-content'), { gap: 1, padding: 3 });
    expectBox(instructions, { gap: '1.25rem', paddingRight: 2 });
    expectBox(screen.getByRole('combobox').parentElement?.parentElement, { marginTop: 0.5 });
    expectBox(instructions, { padding: 0, margin: 0 });
  });
});

describe('Memory', () => {
  it('has the scale in the context management: the cards, the fields and the summary', () => {
    renderForm(<MemoryFormContent projectId={PROJECT} />, { context_enabled: true });
    const toggle = screen.getByTestId('context-management-toggle');
    const field = expectBox(aroundLabel('Preserve Recent Messages'), { gap: 1 });
    expectBox(screen.getByTestId('memory-form-content'), { gap: 1, padding: 3 });
    const card = expectBox(toggle, { gap: 2, paddingY: 1.5, paddingX: 2 });
    expectBox(screen.getByText('Enable context management for new conversations'), { gap: 0.5 });
    const content = expectBox(card.parentElement, { gap: 2, paddingRight: 2 });
    expectBox(content.parentElement, { paddingTop: 0 });
    expectBox(field.parentElement, { gap: 3 });
    expectBox(field.lastElementChild, { padding: 0, margin: 0 });
  });

  it('has the scale in the automatic summary', () => {
    renderForm(<MemoryFormContent projectId={PROJECT} />, { context_enabled: true });
    const guidance = screen.getByTestId('summary-instructions-input');
    expectBox(guidance, { gap: 2 });
    expectBox(guidance, { padding: 0, margin: 0 });
  });

  it('has the scale in the long-term memory, and the text role while all of it changes', async () => {
    server.use(http.put(`${MEMORY}/memory/prompt_lib/:p/:m`, async () => { await delay('infinite'); }));
    renderSettings(<LongTermMemoryManagement projectId={PROJECT} />);
    expectBox(await screen.findByText('style'), { gap: 0.5 });
    const right = expectBox(screen.getByTestId('long-term-memory-add').parentElement, { gap: 1 });
    const row = expectBox(right.parentElement, { gap: 1.5 });
    expectBox(row.parentElement, { gap: 2, paddingRight: 2 });
    await userEvent.click(within(screen.getByTestId('long-term-memory-master-toggle')).getByRole('switch'));
    expectBox(await screen.findByText('Updating all memories…'), { gap: 1, color: role('text') });
  });

  it('has the scale and the text role in the list with no memories', async () => {
    server.use(memories([]));
    renderSettings(<LongTermMemoryManagement projectId={PROJECT} />);
    expectBox(await screen.findByTestId('long-term-memory-empty'), { padding: 3, color: role('text') });
  });

  it('has the text role in the description of a new memory', () => {
    renderSettings(<LongTermMemoryFormDialog open isSaving={false} onClose={vi.fn()} onSubmit={vi.fn()} />);
    expectBox(screen.getByText(/should remember about you in every conversation/), { color: role('text') });
  });
});

describe('Preferences', () => {
  const renderPreferences = (): void => {
    renderSettings(
      <SocketClientContext.Provider value={createTestSocketClient()}>
        <PreferencesFormContent projectId={PROJECT} />
      </SocketClientContext.Provider>,
    );
  };

  it('has the scale round the form and in General', () => {
    renderPreferences();
    const label = screen.getByText('Theme');
    const general = within(screen.getByTestId('preferences-general-section'));
    expectBox(screen.getByTestId('preferences-form-content'), { gap: 3, padding: 3 });
    expectBox(label, { paddingLeft: 1.5 });
    expectBox(label, { gap: '1.25rem', paddingRight: 2 });
    expectBox(general.getAllByRole('button').at(-1), { marginTop: 1, paddingLeft: 1.5 });
  });

  it('has the scale in the voice', () => {
    renderPreferences();
    const slider = expectBox(screen.getByText('Speed'), { gap: 0.5, paddingX: 0.5 });
    expectBox(slider.parentElement, { gap: 3 });
    expectBox(screen.getByTestId('voice-preview-button').parentElement, { gap: 2 });
  });

  it('has the scale and the text role in the sound', () => {
    renderPreferences();
    const title = screen.getAllByText('Sound Notifications').at(-1);
    const volume = screen.getAllByText('Volume').at(-1);
    expectBox(title, { color: role('text') });
    expectBox(title, { gap: 0.5 });
    const card = expectBox(title, { paddingY: 1.5, paddingX: 2 });
    expectBox(card.parentElement, { gap: 2 });
    expectBox(card.closest('[role="region"]')?.parentElement, { paddingTop: 0 });
    expectBox(volume, { color: role('text') });
    expectBox(volume, { gap: 0.5, paddingX: 0.5 });
  });
});

describe('Profile', () => {
  it('has the scale and the text roles in the identity', () => {
    renderSettings(<ProfileIdentity name="Ada Lovelace" email="ada@example.com" avatar="" userId="7" lastLogin="" isFetching={false} />);
    const avatar = screen.getByText('AL');
    const label = screen.getByText('Email:');
    expectBox(screen.getByTestId('profile-identity'), { gap: 3, padding: 3 });
    expectBox(avatar, { color: role('text') });
    expectBox(avatar, { gap: 2 });
    expectBox(screen.getAllByText('Ada Lovelace')[0], { color: role('text') });
    expectBox(label, { color: role('textMuted') });
    expectBox(label, { paddingY: 1.5, paddingX: 0 });
    expectBox(screen.getByText('ada@example.com'), { color: role('text'), paddingY: 0, paddingX: 1 });
  });

  it('has the scale in the default context management and its summary', () => {
    renderSettings(
      <Formik initialValues={{ ...PROFILE_INITIAL_VALUES, context_enabled: true }} onSubmit={() => undefined}>
        <ProfileContextManagement modelList={[]} />
      </Formik>,
    );
    const toggle = expectBox(screen.getByTestId('context-management-toggle').closest('label')?.parentElement, { paddingLeft: 1 });
    const content = expectBox(toggle.parentElement, { gap: 2, paddingRight: 2 });
    expectBox(content.parentElement, { paddingTop: 0 });
    const field = expectBox(aroundLabel('Preserve Recent Messages'), { gap: 1 });
    expectBox(field.parentElement, { gap: 3 });
    expectBox(field.lastElementChild, { padding: 0, margin: 0 });

    const guidance = expectBox(aroundLabel('Additional summary guidance (optional)'), { gap: 0 });
    const strategy = expectBox(guidance, { paddingRight: 2 });
    expectBox(strategy.firstElementChild, { paddingLeft: 1 });
    expectBox(guidance.lastElementChild, { padding: 0, margin: 0 });
    const target = expectBox(aroundLabel('Target Summary Tokens'), { gap: 1 });
    expectBox(target.parentElement, { rowGap: 0, columnGap: 2 });
    const summary = expectBox(strategy.parentElement, { gap: 2, paddingRight: 2 });
    expectBox(summary, { paddingLeft: 2, marginTop: 1 });
  });
});
