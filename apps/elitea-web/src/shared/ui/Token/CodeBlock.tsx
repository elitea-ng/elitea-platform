/**
 * A fenced code block, with an optional copy action.
 *
 * OFF BY DEFAULT, AND THE OFF PATH IS THE OLD MARKUP. Every existing caller of
 * `Markdown` renders exactly the `<pre><code>` it rendered before this file
 * existed; only a caller that passes `copyableCode` gets the wrapper and the
 * button. A caller's visual baseline therefore moves only when it opts in.
 *
 * THE BUTTON COPIES `text`, the code as the lexer read it — never the
 * rendered DOM — so what lands on the clipboard is what the author wrote,
 * whatever the block later grows (highlighting, line numbers).
 *
 * IT IS ALWAYS VISIBLE, not revealed on hover: a control that appears only
 * under a pointer is not there for a keyboard user who tabs onto the block.
 */
import type { ReactNode } from 'react';
import { useCallback, useEffect, useRef, useState } from 'react';

import CheckIcon from '@mui/icons-material/Check';
import ContentCopyIcon from '@mui/icons-material/ContentCopy';
import Box from '@mui/material/Box';
import IconButton from '@mui/material/IconButton';
import type { Theme } from '@mui/material/styles';
import Tooltip from '@mui/material/Tooltip';

import { t } from '@/shared/i18n';
import { handleCopy } from '@/shared/lib/clipboard';

/** How long the button says "Copied" before it offers to copy again. */
const COPIED_RESET_MS = 2000;

function codeBlockSx(theme: Theme) {
  return {
    margin: '0.8em 0',
    padding: '0.75rem 1rem',
    borderRadius: theme.vars.shape.radiusSm,
    background: theme.vars.palette.background.codeMirrorEditor,
    overflowX: 'auto' as const,
  };
}

/** The copyable variant: the wrapper carries the margin so the button can sit on the block's corner. */
const copyableWrapperSx = { position: 'relative', margin: '0.8em 0' } as const;

function copyablePreSx(theme: Theme) {
  return { ...codeBlockSx(theme), margin: 0, paddingRight: theme.spacing(6) };
}

function copyButtonSx(theme: Theme) {
  return {
    position: 'absolute' as const,
    top: theme.spacing(0.5),
    right: theme.spacing(0.5),
    color: theme.vars.palette.role.textMuted,
  };
}

function Pre({ text, sx }: { readonly text: string; readonly sx: (theme: Theme) => object }): ReactNode {
  return (
    <Box
      component="pre"
      sx={sx}
    >
      <Box
        component="code"
        sx={(theme: Theme) => ({ fontFamily: theme.typography.fontFamilyMono })}
      >
        {text}
      </Box>
    </Box>
  );
}

function CopyableCodeBlock({ text }: { readonly text: string }): ReactNode {
  const [copied, setCopied] = useState(false);
  const timerRef = useRef<ReturnType<typeof setTimeout> | null>(null);

  useEffect(
    () => () => {
      if (timerRef.current !== null) clearTimeout(timerRef.current);
    },
    [],
  );

  const onCopy = useCallback(() => {
    handleCopy(text)
      .then(() => {
        setCopied(true);
        if (timerRef.current !== null) clearTimeout(timerRef.current);
        timerRef.current = setTimeout(() => {
          setCopied(false);
        }, COPIED_RESET_MS);
      })
      .catch(() => {
        // Both the Clipboard API and the textarea fallback refused (an iframe
        // without clipboard permission). Nothing was copied, so the button
        // does not claim it was; it stays "Copy code" for another try.
      });
  }, [text]);

  const label = copied
    ? t('shared.ui.markdown.codeCopied', 'Copied')
    : t('shared.ui.markdown.copyCode', 'Copy code');

  return (
    <Box
      sx={copyableWrapperSx}
      data-testid="markdown-code-block"
    >
      <Pre
        text={text}
        sx={copyablePreSx}
      />
      <Tooltip
        title={label}
        placement="left"
      >
        <IconButton
          size="small"
          aria-label={label}
          data-testid="markdown-copy-code"
          sx={copyButtonSx}
          onClick={onCopy}
        >
          {copied ? <CheckIcon fontSize="small" /> : <ContentCopyIcon fontSize="small" />}
        </IconButton>
      </Tooltip>
    </Box>
  );
}

interface CodeBlockProps {
  /** The code as the lexer read it — what the copy action puts on the clipboard. */
  readonly text: string;
  /** Render the copy action. Off by default: the block is the plain `<pre><code>` it always was. */
  readonly copyable?: boolean;
}

export function CodeBlock({ text, copyable = false }: CodeBlockProps): ReactNode {
  return copyable ? (
    <CopyableCodeBlock text={text} />
  ) : (
    <Pre
      text={text}
      sx={codeBlockSx}
    />
  );
}
