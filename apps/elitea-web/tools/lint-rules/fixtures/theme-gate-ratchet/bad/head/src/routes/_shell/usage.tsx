import { createFileRoute } from '@tanstack/react-router';
import { Usage } from '@/pages/reports/Usage';
export const Route = createFileRoute('/_shell/usage')({ component: Usage });
