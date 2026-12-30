import { createFileRoute } from '@tanstack/react-router';
import { Monitoring } from '@/pages/settings/Monitoring';
export const Route = createFileRoute('/_shell/monitoring')({ component: Monitoring });
