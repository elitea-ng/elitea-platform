/**
 * ProfileUserInfo — displays the current user's name, avatar, and email.
 */
import Box from '@mui/material/Box';
import Skeleton from '@mui/material/Skeleton';
import Typography from '@mui/material/Typography';

import { profileAvatarColor } from '../../lib/avatarColor';

function getInitials(name: string): string {
  return name
    .split(' ')
    .map((n) => n.charAt(0).toUpperCase())
    .join('')
    .slice(0, 2);
}

function ProfileUserInfoSkeleton() {
  return (
    <Box sx={styles.container}>
      <Box sx={styles.textContainer}>
        <Skeleton variant="circular" width={36} height={36} />
        <Skeleton variant="rectangular" width={160} height={24} sx={styles.nameSkeleton} />
        <Skeleton variant="rectangular" width={200} height={18} sx={styles.emailSkeleton} />
      </Box>
    </Box>
  );
}

export interface ProfileUserInfoProps {
  name: string;
  avatar: string;
  email: string;
  isFetching: boolean;
}

export function ProfileUserInfo({ name, avatar, email, isFetching }: ProfileUserInfoProps) {
  if (isFetching) {
    return <ProfileUserInfoSkeleton />;
  }

  return (
    /*
     * `data-testid` is load-bearing for the @visual suite (#174).
     *
     * The settings-personalization snapshot used to wait on
     * `getByRole('textbox').first()`. Every textbox on this page — Default User
     * Instructions, Max Context Tokens, … — is rendered by the Formik form
     * REGARDLESS of `isFetching`, initialised from `undefined` author data, so
     * that landmark was satisfied while this block was still the skeleton
     * above. Same latent defect as the one that made the settings-analytics
     * baseline a photograph of a spinner (#159). This element exists only on
     * the resolved branch.
     */
    <Box sx={styles.container} data-testid="profile-user-info">
      <Box sx={styles.textContainer}>
        {avatar ? (
          <img
            src={avatar}
            alt={name}
            style={{ width: 36, height: 36, borderRadius: 'var(--el-shape-radiusPill, 9999px)', objectFit: 'cover' }}
          />
        ) : (
          <Box
            sx={{
              width: 36,
              height: 36,
              borderRadius: 'var(--el-shape-radiusPill, 9999px)',
              backgroundColor: profileAvatarColor(name || ''),
              color: 'text.secondary',
              display: 'flex',
              alignItems: 'center',
              justifyContent: 'center',
              fontSize: ({ typography }) => typography.headingLarge.fontSize,
            }}
          >
            {getInitials(name)}
          </Box>
        )}
        <Typography variant="headingSmall" color="text.secondary" sx={styles.nameText}>
          {name}
        </Typography>
        {email && (
          <Typography variant="bodySmall" color="text.primary" sx={styles.emailText}>
            {email}
          </Typography>
        )}
      </Box>
    </Box>
  );
}

const styles = {
  container: {
    display: 'flex',
    alignItems: 'center',
    justifyContent: 'center',
    marginBottom: '1.5rem',
  },
  textContainer: {
    display: 'flex',
    flexDirection: 'column',
    alignItems: 'center',
  },
  nameText: {
    marginTop: '0.5rem',
  },
  nameSkeleton: {
    marginTop: '0.5rem',
  },
  emailText: {
    marginTop: '0.25rem',
  },
  emailSkeleton: {
    marginTop: '0.625rem',
  },
};
