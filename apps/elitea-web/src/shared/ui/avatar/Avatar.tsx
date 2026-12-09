import type { ReactNode } from 'react';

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
  /** Without an accessible name, the avatar is decorative. */
  readonly alt?: string | undefined;
}

/**
 * The legacy rule of `getInitials` (first letter of the first and the last word), taken by code point:
 * `getInitials` slices UTF-16 units, so a word starting with an emoji or a CJK extension letter would show half
 * a character. `getInitials` itself keeps its callers' pixels.
 */
function initialsOf(name: string): string {
  const words = name.split(' ');
  const first = Array.from(words[0] ?? '')[0] ?? '';
  const last = words.length > 1 ? (Array.from(words[words.length - 1] ?? '')[0] ?? '') : '';
  return `${first}${last}`.toUpperCase();
}

/** A blank alt or src counts as absent: no unnamed role="img", no request for the page's own URL. */
function present(value: string | undefined): string | undefined {
  return value?.trim() || undefined;
}

/** The initials, or an icon when the account is deleted or the name is blank. */
function Fallback({ name, deleted, size }: { readonly name: string; readonly deleted: boolean; readonly size: number }) {
  const normalizedName = name.trim().replace(/\s+/g, ' ');
  if (!deleted && normalizedName !== '') return initialsOf(normalizedName);
  const Icon = deleted ? PersonOffOutlinedIcon : PersonOutlinedIcon;
  const iconSize = `${Math.round(size / 2) / 16}rem`;
  return <Icon sx={{ display: 'block', width: iconSize, height: iconSize }} />;
}

/** A person's photo, initials, or icon (ADR-0062 decision 4, stage 2a). */
export function Avatar({ name, src, size = 20, shape = 'circle', deleted = false, alt }: AvatarProps): ReactNode {
  const label = present(alt);
  const photo = deleted ? undefined : present(src);

  return (
    <MuiAvatar
      src={photo}
      alt={label ?? ''}
      variant={shape === 'rounded' ? 'rounded' : 'circular'}
      slotProps={{
        root: (ownerState) => {
          // MUI sets colorDefault after its image loader selects the fallback.
          // Read that state so a failed photo transfers its name to the root.
          const fallback = 'colorDefault' in ownerState && ownerState.colorDefault === true;
          return {
            'aria-hidden': !label || undefined,
            role: label && fallback ? 'img' : undefined,
            'aria-label': label && fallback ? label : undefined,
          };
        },
      }}
      sx={(theme) => ({
        width: `${size / 16}rem`,
        height: `${size / 16}rem`,
        ...typeScale(theme.typography[avatarInitialsType(size)]),
        borderRadius: shape === 'rounded' ? theme.vars.shape.radiusSm : theme.vars.shape.radiusPill,
        backgroundColor: theme.vars.palette.role.selected,
        color: theme.vars.palette.role.text,
      })}
    >
      <span aria-hidden>
        <Fallback name={name} deleted={deleted} size={size} />
      </span>
    </MuiAvatar>
  );
}
