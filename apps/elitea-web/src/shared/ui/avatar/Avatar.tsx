import { useState, type ReactNode } from 'react';

import PersonOffOutlinedIcon from '@mui/icons-material/PersonOffOutlined';
import PersonOutlinedIcon from '@mui/icons-material/PersonOutlined';
import MuiAvatar from '@mui/material/Avatar';

import { avatarInitialsType, typeScale } from '@/shared/brand/typeScale';

export type AvatarSize = 20 | 24 | 28 | 32 | 36 | 44 | 64;

export interface AvatarProps {
  /** The person's name supplies the initials. */
  readonly name: string;
  /** An absent, empty, or failed photo uses the fallback. */
  readonly src?: string | undefined;
  /** The edge in pixels. */
  readonly size: AvatarSize;
  readonly shape?: 'circle' | 'rounded' | undefined;
  /** A deleted account always shows the deleted-person icon. */
  readonly deleted?: boolean | undefined;
  /**
   * The fill, for a per-person colour such as `stringToColor(name)`. Any CSS colour string or palette token
   * (`theme.vars.palette...`). Without it the avatar uses the selected-role fill. The text keeps the text role.
   */
  readonly color?: string | undefined;
  /** Without an accessible name, the avatar is decorative. */
  readonly alt?: string | undefined;
}

const graphemes = new Intl.Segmenter(undefined, { granularity: 'grapheme' });

function firstGrapheme(word: string): string {
  return graphemes.segment(word)[Symbol.iterator]().next().value?.segment ?? '';
}

/**
 * The legacy rule of `getInitials` (first letter of the first and the last word), taken by user-perceived
 * character: `getInitials` slices UTF-16 units, so a flag, a ZWJ family, or an accented letter in combining form
 * would show a fragment. `getInitials` itself keeps its callers' pixels.
 */
function initialsOf(name: string): string {
  const words = name.split(' ');
  const first = firstGrapheme(words[0] ?? '');
  const last = words.length > 1 ? firstGrapheme(words[words.length - 1] ?? '') : '';
  return `${first}${last}`.toUpperCase();
}

/** A blank alt or src counts as absent: no unnamed role="img", no request for the page's own URL. */
function present(value: string | undefined): string | undefined {
  return value?.trim() || undefined;
}

/** The initials, or an icon when the account is deleted or the name is blank. */
function Fallback({
  name,
  deleted,
  size,
}: {
  readonly name: string;
  readonly deleted: boolean;
  readonly size: number;
}) {
  const normalizedName = name.trim().replace(/\s+/g, ' ');
  if (!deleted && normalizedName !== '') return initialsOf(normalizedName);
  const Icon = deleted ? PersonOffOutlinedIcon : PersonOutlinedIcon;
  const iconSize = `${Math.round(size / 2) / 16}rem`;
  return <Icon sx={{ display: 'block', width: iconSize, height: iconSize }} />;
}

/** The photo to request, and the handler that drops it. A failure belongs to one src: a new src is tried again. */
function usePhoto(src: string | undefined, deleted: boolean) {
  const [failedSrc, setFailedSrc] = useState<string | undefined>(undefined);
  const requested = deleted ? undefined : present(src);
  const photo = requested !== undefined && requested !== failedSrc ? requested : undefined;
  return { photo, onError: () => setFailedSrc(requested) };
}

/** A person's photo, initials, or icon (ADR-0062 decision 4, stage 2a). */
export function Avatar({ name, src, size, shape = 'circle', deleted = false, color, alt }: AvatarProps): ReactNode {
  const label = present(alt);
  const { photo, onError } = usePhoto(src, deleted);
  const showsFallback = photo === undefined;

  return (
    <MuiAvatar
      src={photo}
      alt={label ?? ''}
      variant={shape === 'rounded' ? 'rounded' : 'circular'}
      slotProps={{
        root: {
          'aria-hidden': !label || undefined,
          role: label && showsFallback ? 'img' : undefined,
          'aria-label': label && showsFallback ? label : undefined,
        },
        img: { onError },
      }}
      sx={(theme) => ({
        width: `${size / 16}rem`,
        height: `${size / 16}rem`,
        ...typeScale(theme.typography[avatarInitialsType(size)]),
        borderRadius: shape === 'rounded' ? theme.vars.shape.radiusSm : theme.vars.shape.radiusPill,
        backgroundColor: color ?? theme.vars.palette.role.selected,
        color: theme.vars.palette.role.text,
      })}
    >
      <span aria-hidden>
        <Fallback name={name} deleted={deleted} size={size} />
      </span>
    </MuiAvatar>
  );
}
