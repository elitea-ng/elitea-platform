import { t } from '@/shared/i18n';

import { humanizeKey } from './connectorRequestLabels';

/** The words for a toolkit category; the raw value stays what the column sorts and the tests address by. */
export function toolkitCategoryLabel(category: string): string {
  switch (category) {
    case 'project_management':
      return t('pages.admin.toolkitTypes.category.project_management', 'Project management');
    case 'code_repositories':
      return t('pages.admin.toolkitTypes.category.code_repositories', 'Code repositories');
    case 'development':
      return t('pages.admin.toolkitTypes.category.development', 'Development');
    case 'communication':
      return t('pages.admin.toolkitTypes.category.communication', 'Communication');
    case 'testing':
      return t('pages.admin.toolkitTypes.category.testing', 'Testing');
    case 'documentation':
      return t('pages.admin.toolkitTypes.category.documentation', 'Documentation');
    case 'cloud':
      return t('pages.admin.toolkitTypes.category.cloud', 'Cloud');
    case 'data':
      return t('pages.admin.toolkitTypes.category.data', 'Data');
    case 'analytics':
      return t('pages.admin.toolkitTypes.category.analytics', 'Analytics');
    case 'productivity':
      return t('pages.admin.toolkitTypes.category.productivity', 'Productivity');
    case 'other':
      return t('pages.admin.toolkitTypes.category.other', 'Other');
    default:
      return humanizeKey(category);
  }
}
