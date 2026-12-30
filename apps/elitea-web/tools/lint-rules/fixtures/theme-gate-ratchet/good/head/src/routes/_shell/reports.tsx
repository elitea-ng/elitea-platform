import { createFileRoute } from '@tanstack/react-router';
import { AccessGuard } from '@/features/access/ui/AccessGuard';
import { Reports } from '@/pages/reports/Reports';
export const Route = createFileRoute('/_shell/reports')({ component: GuardedReports });
function GuardedReports() {
  return (
    <AccessGuard>
      <Reports />
    </AccessGuard>
  );
}
