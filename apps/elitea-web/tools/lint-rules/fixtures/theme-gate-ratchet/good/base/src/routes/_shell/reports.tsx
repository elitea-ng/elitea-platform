import { createFileRoute } from '@tanstack/react-router';
import { Reports } from '@/pages/reports/Reports';
export const Route = createFileRoute('/_shell/reports')({ component: Reports });
