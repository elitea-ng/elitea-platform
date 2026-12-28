import { fireEvent, render, screen } from '@testing-library/react-native';

import { isRemovable } from '@/features/chat/ParticipantsSheet';
import { TargetChip } from '@/features/chat/TargetChip';
import { gid } from '@/test/ids';

const option = (participantId: number, name: string) => ({ participantId: gid(participantId), name, agentId: gid(participantId * 10), agentProjectId: gid(7), versionId: gid(1) });

describe('TargetChip', () => {
  it('names the addressed agent and switches to another one', async () => {
    const onChoose = jest.fn();
    const choices = [option(2, 'Research'), option(5, 'Approver')];
    await render(<TargetChip current={choices[0]} choices={choices} onChoose={onChoose} />);
    await fireEvent.press(screen.getByLabelText('To: Research'));
    await fireEvent.press(screen.getByRole('radio', { name: 'Approver' }));
    expect(onChoose).toHaveBeenCalledWith(gid(5));
  });
});

describe('isRemovable', () => {
  it('lets mobile remove people (not me) and agents, never toolkits or models', () => {
    expect(isRemovable({ id: gid(1), entity_name: 'user', entity_meta: { id: gid(9) } }, gid(9))).toBe(false);
    expect(isRemovable({ id: gid(4), entity_name: 'user', entity_meta: { id: gid(42) } }, gid(9))).toBe(true);
    expect(isRemovable({ id: gid(2), entity_name: 'application' }, gid(9))).toBe(true);
    expect(isRemovable({ id: gid(3), entity_name: 'pipeline' }, gid(9))).toBe(true);
    expect(isRemovable({ id: gid(8), entity_name: 'toolkit' }, gid(9))).toBe(false);
    expect(isRemovable({ id: gid(7), entity_name: 'dummy' }, gid(9))).toBe(false);
  });
});
