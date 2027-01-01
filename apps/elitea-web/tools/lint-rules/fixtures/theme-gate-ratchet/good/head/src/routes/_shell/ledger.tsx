import { createFileRoute } from '@tanstack/react-router';
import { Ledger } from '@/pages/reports/Ledger';
export const Route = createFileRoute('/_shell/ledger')({ component: Ledger });
