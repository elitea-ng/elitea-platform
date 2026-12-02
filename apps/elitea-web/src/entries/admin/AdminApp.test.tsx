/**
 * The boot-time admin access gate (smoke finding: a non-admin who opened
 * `/admin/app` saw the full console shell, because `router.tsx` mounted the
 * route tree unconditionally).
 *
 * This mounts the REAL entry composition — `AdminApp`, which is exactly what
 * `src/entries/admin/main.tsx` renders — rather than the router directly the
 * way `AdminNav.test.tsx` does, because the property under test is "the
 * router never mounts for a refused caller", and a test that builds the
 * router itself cannot see that gate skip its own construction.
 *
 * `window.admin_ui_config.access` is the ONLY source the gate reads: the Go
 * handler (`services/elitea-main/internal/api/adminui/handler.go`) injects it
 * once into the served HTML, before this bundle's script tag, so there is
 * nothing here for msw to intercept. A wholly absent config fails closed, the
 * same as "denied". The injected permission list is gone (ADR-0059 R4.9,
 * issue 2623): a list the page still carried is never read.
 */
import { cleanup, configure, render, screen, waitFor } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { configureGeneratedClient, resetGeneratedClient } from '@/shared/api/generated/mutator';

import { AdminApp } from './AdminApp';
import { testTimeout } from '@/test/timeouts';

// This file mounts the real router through `AdminApp` (lazy route chunks
// included), same as `pages/pipelines/EditPipeline.test.tsx`: both the
// async-util wait and vitest's own per-test limit need headroom under CI
// coverage instrumentation.
configure({ asyncUtilTimeout: testTimeout(5_000) });
vi.setConfig({ testTimeout: testTimeout(30_000) });

interface AdminUiConfigWindow {
  admin_ui_config?: { permissions?: readonly string[]; access?: string };
}

// The navigation waits for the console capability document (ADR-0059
// R3.2), read through the generated client; the MSW default answers it.
beforeEach(() => {
  configureGeneratedClient({ baseUrl: 'https://elitea.example' });
});

afterEach(() => {
  cleanup();
  resetGeneratedClient();
  delete (window as unknown as AdminUiConfigWindow).admin_ui_config;
});

describe('AdminApp boot gate', () => {
  it('mounts the admin router and sidebar for a granted caller', async () => {
    (window as unknown as AdminUiConfigWindow).admin_ui_config = { access: 'granted' };

    render(<AdminApp />);

    expect(await screen.findByTestId('admin-nav')).toBeInTheDocument();
    expect(screen.queryByTestId('admin-access-denied')).not.toBeInTheDocument();
  });

  it('renders the 403 page, not the router, for a denied caller', async () => {
    (window as unknown as AdminUiConfigWindow).admin_ui_config = { access: 'denied' };

    render(<AdminApp />);

    expect(await screen.findByTestId('admin-access-denied')).toBeInTheDocument();
    expect(screen.queryByTestId('admin-nav')).not.toBeInTheDocument();
    expect(screen.getByRole('heading', { name: 'Nice Try, Hacker!' })).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'Back to the app now' })).toHaveAttribute('href', '/app/');
  });

  it('renders the 403 page for a caller the handler never resolved at all', async () => {
    // No `window.admin_ui_config` at all: a page the handler did not serve.
    // It fails closed, the same as "denied", never the console.
    render(<AdminApp />);

    expect(await screen.findByTestId('admin-access-denied')).toBeInTheDocument();
    expect(screen.queryByTestId('admin-nav')).not.toBeInTheDocument();
  });

  it('reads no permission list: a list without "granted" access never mounts the console', async () => {
    (window as unknown as AdminUiConfigWindow).admin_ui_config = { permissions: ['admin.auth.users'] };

    render(<AdminApp />);

    expect(await screen.findByTestId('admin-access-denied')).toBeInTheDocument();
    expect(screen.queryByTestId('admin-nav')).not.toBeInTheDocument();
  });

  it('never constructs the admin route tree for a refused caller', async () => {
    (window as unknown as AdminUiConfigWindow).admin_ui_config = { access: 'denied' };

    render(<AdminApp />);
    await screen.findByTestId('admin-access-denied');

    // Give any lazy route chunk a tick to have mounted if it were going to.
    await waitFor(() => {
      expect(screen.queryByRole('heading', { name: 'Users' })).not.toBeInTheDocument();
    });
  });

  describe('the handler-stated access reason', () => {
    afterEach(() => {
      window.history.replaceState(null, '', '/');
    });

    it('"granted" mounts the console', async () => {
      (window as unknown as AdminUiConfigWindow).admin_ui_config = { access: 'granted' };
      render(<AdminApp />);
      expect(await screen.findByTestId('admin-nav')).toBeInTheDocument();
    });

    it('"denied" shows the Nice Try page', async () => {
      (window as unknown as AdminUiConfigWindow).admin_ui_config = { access: 'denied' };
      render(<AdminApp />);
      expect(await screen.findByRole('heading', { name: 'Nice Try, Hacker!' })).toBeInTheDocument();
    });

    it('"unauthenticated" is a sign-in problem: no hacker copy, no console', async () => {
      // `auth_retry` is the loop guard: it keeps this test from navigating.
      window.history.replaceState(null, '', '/admin/app/users?auth_retry=1');
      (window as unknown as AdminUiConfigWindow).admin_ui_config = { access: 'unauthenticated' };
      render(<AdminApp />);

      expect(await screen.findByTestId('admin-sign-in-redirect')).toBeInTheDocument();
      expect(screen.queryByText('Nice Try, Hacker!')).not.toBeInTheDocument();
      expect(screen.queryByTestId('admin-nav')).not.toBeInTheDocument();
    });

    it('"unavailable" is neutral: no hacker copy and no countdown', async () => {
      (window as unknown as AdminUiConfigWindow).admin_ui_config = { access: 'unavailable' };
      render(<AdminApp />);

      expect(await screen.findByRole('heading', { name: "We couldn't check your permissions" })).toBeInTheDocument();
      expect(screen.queryByText('Nice Try, Hacker!')).not.toBeInTheDocument();
      expect(screen.queryByRole('status')).not.toBeInTheDocument();
      expect(screen.getByRole('button', { name: 'Try again' })).toBeInTheDocument();
    });
  });
});
