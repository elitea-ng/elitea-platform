import { createFileRoute } from '@tanstack/react-router';
import { Analytics } from '@/features/analytics/ui/Analytics';
import { ListPageTemplate } from '@/widgets/page-templates';
export const Route = createFileRoute('/_shell/analytics')({
  component: () => (
    <ListPageTemplate>
      <Analytics />
    </ListPageTemplate>
  ),
});
