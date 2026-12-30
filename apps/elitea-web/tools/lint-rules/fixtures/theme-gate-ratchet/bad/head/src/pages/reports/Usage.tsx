import { ServicePageTemplate } from '@/widgets/page-templates';
export const Usage = ({ found }: { found: boolean }) => {
  if (!found) return <ServicePageTemplate title="Not found" />;
  return <main>Usage</main>;
};
