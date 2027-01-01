import { createFileRoute } from '@tanstack/react-router';
import { Archive } from '@/pages/archive/Archive';
export const Route = createFileRoute('/_shell/archive')({ component: Archive });
