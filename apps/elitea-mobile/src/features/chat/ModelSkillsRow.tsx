import { Switch } from 'react-native';

import { skillPinErrorText, useSetConversationModelSkills } from '@/api/queries/conversationSkills';
import { useDesign } from '@/design/DesignProvider';
import { ListRow } from '@/ui';
import type { ObjectId } from '@/api/ids';

/**
 * "Let the model use project skills" (ADR-0050 amendment 3, decision 3), in the conversation
 * sheet's Skills section. On by default. Off: every later turn here gets its pinned and picked
 * skills only, whichever agent or model answers. The agent version's own setting always wins.
 * The server audits each change. The sheet passes the value from its own read of the
 * conversation's skills: a second query observer mounting here, after the pins arrived, would
 * refetch the list and could show an answer the pins did not come from.
 */
export function ModelSkillsRow({
  projectId,
  conversationId,
  value,
  disabled,
  onError,
}: {
  projectId: ObjectId;
  conversationId: string;
  /** "Let the model use project skills" as the server holds it; null when it is not known. */
  value: boolean | null;
  disabled: boolean;
  onError: (message: string) => void;
}) {
  const { colors } = useDesign();
  const set = useSetConversationModelSkills(projectId, conversationId);
  if (value === null) return null;
  return (
    <ListRow
      title="Let the model use project skills"
      subtitle="Off: pinned and picked skills only."
      trailing={
        <Switch
          testID="conversation-model-skills"
          accessibilityLabel="Let the model use project skills"
          value={value}
          disabled={disabled || set.isPending}
          onValueChange={(on) => set.mutate(on, { onError: (e) => onError(skillPinErrorText(e)) })}
          trackColor={{ true: colors.accent }}
        />
      }
    />
  );
}
