import { Switch } from 'react-native';

import { skillPinErrorText, useConversationModelSkills, useSetConversationModelSkills } from '@/api/queries/conversationSkills';
import { useDesign } from '@/design/DesignProvider';
import { ListRow } from '@/ui';

/**
 * "Let the model use project skills" (ADR-0050 amendment 3, decision 3), in the conversation
 * sheet's Skills section. On by default. Off: every later turn here gets its pinned and picked
 * skills only, whichever agent or model answers. The agent version's own setting always wins.
 * The server audits each change.
 */
export function ModelSkillsRow({
  projectId,
  conversationId,
  disabled,
  onError,
}: {
  projectId: number;
  conversationId: string;
  disabled: boolean;
  onError: (message: string) => void;
}) {
  const { colors } = useDesign();
  const read = useConversationModelSkills(projectId, conversationId, true);
  const set = useSetConversationModelSkills(projectId, conversationId);
  if (read.data === null || read.data === undefined) return null;
  return (
    <ListRow
      title="Let the model use project skills"
      subtitle="Off: pinned and picked skills only."
      trailing={
        <Switch
          testID="conversation-model-skills"
          accessibilityLabel="Let the model use project skills"
          value={read.data}
          disabled={disabled || set.isPending}
          onValueChange={(on) => set.mutate(on, { onError: (e) => onError(skillPinErrorText(e)) })}
          trackColor={{ true: colors.accent }}
        />
      }
    />
  );
}
