/** The line that stands for the part of a long thread that is not mounted (`transcriptTail`). */
import Button from '@mui/material/Button';
import type { Theme } from '@mui/material/styles';

export function ShowEarlier({ label, onClick, testId }: { label: string; onClick: () => void; testId: string }): React.JSX.Element {
  return (
    <Button size="small" onClick={onClick} data-testid={testId} sx={(theme: Theme) => ({ alignSelf: 'flex-start', color: theme.vars.palette.text.metrics })}>
      {label}
    </Button>
  );
}
