import type { ReactNode } from 'react';

import PersonOffOutlinedIcon from '@mui/icons-material/PersonOffOutlined';
import PersonOutlinedIcon from '@mui/icons-material/PersonOutlined';
import MuiAvatar from '@mui/material/Avatar';

import { avatarInitialsType, typeScale } from '@/shared/brand/typeScale';
import { getInitials } from '@/shared/lib/string';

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

/** A person's photo, initials, or icon (ADR-0062 decision 4, stage 2a). */
export function Avatar({ name, src, size = 20, shape = 'circle', deleted = false, alt }: AvatarProps): ReactNode {
  const normalizedName = name.trim().replace(/\s+/g, ' ');
  const Icon = deleted ? PersonOffOutlinedIcon : PersonOutlinedIcon;
  const iconSize = `${Math.round(size / 2) / 16}rem`;

  return (
    <MuiAvatar
      src={deleted ? undefined : src || undefined}
      alt={alt || ''}
      variant={shape === 'rounded' ? 'rounded' : 'circular'}
      slotProps={{
        root: (ownerState) => {
          // MUI sets colorDefault after its image loader selects the fallback.
          // Read that state so a failed photo transfers its name to the root.
          const fallback = 'colorDefault' in ownerState && ownerState.colorDefault === true;
          return {
            'aria-hidden': !alt || undefined,
            role: alt && fallback ? 'img' : undefined,
            'aria-label': alt && fallback ? alt : undefined,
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
        {deleted || normalizedName === '' ? (
          <Icon sx={{ display: 'block', width: iconSize, height: iconSize }} />
        ) : (
          getInitials(normalizedName)
        )}
      </span>
    </MuiAvatar>
  );
}
