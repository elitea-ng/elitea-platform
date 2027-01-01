import { createRoute, type AnyRoute } from '@tanstack/react-router';
import { lazyRouteComponent } from '@/shared/lib/chunk-load-guard';
const AdminLimits = lazyRouteComponent(() => import('./AdminLimits'), 'AdminLimits');
export const limitsRoute = (rootRoute: AnyRoute) =>
  createRoute({ getParentRoute: () => rootRoute, path: '/limits', component: AdminLimits });
