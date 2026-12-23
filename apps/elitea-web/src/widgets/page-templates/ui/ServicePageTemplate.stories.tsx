import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';
import type { Meta, StoryObj } from '@storybook/react-vite';
import { expect, within } from 'storybook/test';

import { BaseBtn } from '@/shared/ui/BaseBtn';
import { LockIcon } from '@/shared/ui/icons/lock-icon';
import { STORY_VARIANTS, expectVariant } from '@/test/storyVariants';

import { ServicePageTemplate, type ServicePageTemplateProps } from '..';

/*
 * A service page is itself a state, so its stories are the kinds of service
 * page the app has today, with their copy (`src/shared/i18n/en.json`):
 * not found (`routes/__404.tsx`), no access with the roles that open it
 * (`pages/admin/AdminItemAccessDenied.tsx`), a failed check with a retry
 * (`AdminAccessUnavailable.tsx`) and the sign-in step while it redirects
 * (`AdminSignInRedirect.tsx`, no button). The data is props.
 */
const KINDS = {
  notFound: {
    testId: 'not-found-page',
    code: '404',
    title: 'Page not found',
    message: 'This page does not exist or has moved.',
    actions: (
      <>
        <BaseBtn variant="contained">Go to the home page</BaseBtn>
        <BaseBtn variant="secondary">Go back</BaseBtn>
      </>
    ),
  },
  noAccess: {
    testId: 'no-access-page',
    icon: <LockIcon width={56} height={56} />,
    title: 'You cannot open Users',
    message: 'Your administration roles do not include Users. The server refuses its pages and changes for you.',
    details: (
      // The card centres its text; a centred list leaves its markers away from the items.
      <Box sx={{ textAlign: 'start' }}>
        <Typography component="p" variant="bodyMedium">
          These roles open it:
        </Typography>
        <Box component="ul" sx={{ margin: 0, paddingInlineStart: 2.5 }}>
          <Typography component="li" variant="bodyMedium">
            Administrator
          </Typography>
          <Typography component="li" variant="bodyMedium">
            User manager
          </Typography>
        </Box>
      </Box>
    ),
  },
  failed: {
    testId: 'failed-page',
    title: "We couldn't check your permissions",
    message: 'Something went wrong on our side. Try again in a moment.',
    actions: <BaseBtn variant="contained">Try again</BaseBtn>,
  },
  signIn: {
    testId: 'sign-in-page',
    title: 'Sign in to continue',
  },
} satisfies Record<string, ServicePageTemplateProps>;

type KindName = keyof typeof KINDS;

/** What each kind shows in its zones, so a story fails when a zone is lost. */
const SHOWN: Record<KindName, (canvasElement: HTMLElement) => Promise<void>> = {
  notFound: async (canvasElement) => {
    const canvas = within(canvasElement);
    await expect(canvas.getByText('404')).toBeInTheDocument();
    await expect(canvas.getByRole('button', { name: 'Go to the home page' })).toBeInTheDocument();
    await expect(canvas.getByRole('button', { name: 'Go back' })).toBeInTheDocument();
  },
  noAccess: async (canvasElement) => {
    const canvas = within(canvasElement);
    await expect(canvas.getAllByRole('listitem')).toHaveLength(2);
    await expect(canvasElement.querySelector('svg[width="56"]')).toBeInTheDocument();
  },
  failed: async (canvasElement) => {
    const canvas = within(canvasElement);
    await expect(canvas.getByRole('button', { name: 'Try again' })).toBeInTheDocument();
  },
  signIn: async (canvasElement) => {
    const canvas = within(canvasElement);
    await expect(canvas.queryByRole('button')).toBeNull();
  },
};
type VariantName = keyof typeof STORY_VARIANTS;

const meta = {
  title: 'widgets/page-templates/ServicePageTemplate',
  component: ServicePageTemplate,
  parameters: { a11y: { test: 'error' }, layout: 'fullscreen' },
} satisfies Meta<typeof ServicePageTemplate>;

export default meta;
type Story = StoryObj<typeof meta>;

function story(kind: KindName, variant: VariantName): Story {
  const props: ServicePageTemplateProps = KINDS[kind];
  return {
    args: props,
    globals: { ...STORY_VARIANTS[variant] },
    play: async ({ canvasElement }) => {
      const canvas = within(canvasElement);
      await expect(canvas.getByRole('heading', { level: 1, name: props.title })).toBeInTheDocument();
      if (typeof props.message === 'string') await expect(canvas.getByText(props.message)).toBeInTheDocument();
      await SHOWN[kind](canvasElement);
      // The page names the product of the served pack, not of the theme.
      const product = canvas.queryByText('Contoso Machina');
      await expect(product !== null).toBe(variant === 'foreign');
      await expectVariant(canvasElement, STORY_VARIANTS[variant]);
    },
  };
}

export const NotFoundDark = story('notFound', 'dark');
export const NotFoundLight = story('notFound', 'light');
export const NotFoundForeignBrand = story('notFound', 'foreign');
export const NotFoundRightToLeft = story('notFound', 'rtl');
export const NotFoundCompact = story('notFound', 'compact');

export const NoAccessDark = story('noAccess', 'dark');
export const NoAccessLight = story('noAccess', 'light');
export const NoAccessForeignBrand = story('noAccess', 'foreign');
export const NoAccessRightToLeft = story('noAccess', 'rtl');
export const NoAccessCompact = story('noAccess', 'compact');

export const FailedDark = story('failed', 'dark');
export const FailedLight = story('failed', 'light');
export const FailedForeignBrand = story('failed', 'foreign');
export const FailedRightToLeft = story('failed', 'rtl');
export const FailedCompact = story('failed', 'compact');

export const SignInDark = story('signIn', 'dark');
export const SignInLight = story('signIn', 'light');
export const SignInForeignBrand = story('signIn', 'foreign');
export const SignInRightToLeft = story('signIn', 'rtl');
export const SignInCompact = story('signIn', 'compact');
