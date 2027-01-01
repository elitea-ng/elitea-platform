// The words the generator builds names and descriptions from. The domains of
// the anchors (the items the cases are about) are not in DOMAINS, so a filler
// item never covers what a case asks for.

export const DOMAINS = [
  'purchase orders', 'expense claims', 'travel bookings', 'job applications', 'meeting minutes', 'security alerts',
  'access requests', 'server incidents', 'database backups', 'customer surveys', 'product reviews', 'warranty claims',
  'shipping labels', 'stock levels', 'price lists', 'contract renewals', 'tax forms', 'payroll runs', 'leave requests',
  'training courses', 'press releases', 'social posts', 'newsletter drafts', 'bug reports', 'code reviews',
  'test plans', 'deployment plans', 'data exports', 'sales leads', 'event invitations', 'office supplies', 'parking permits',
  'legal clauses', 'audit findings', 'vendor contracts', 'recipe cards', 'lab results', 'fleet maintenance', 'grant proposals', 'style guides',
];

export const TASKS = [
  { verb: 'summarise', third: 'Summarises', noun: 'Summariser' },
  { verb: 'classify', third: 'Classifies', noun: 'Classifier' },
  { verb: 'draft', third: 'Drafts', noun: 'Drafter' },
  { verb: 'check', third: 'Checks', noun: 'Checker' },
  { verb: 'route', third: 'Routes', noun: 'Router' },
  { verb: 'forecast', third: 'Forecasts', noun: 'Forecaster' },
  { verb: 'archive', third: 'Archives', noun: 'Archiver' },
  { verb: 'translate', third: 'Translates', noun: 'Translator' },
  { verb: 'prioritise', third: 'Prioritises', noun: 'Prioritiser' },
  { verb: 'validate', third: 'Validates', noun: 'Validator' },
  { verb: 'schedule', third: 'Schedules', noun: 'Scheduler' },
  { verb: 'extract data from', third: 'Extracts data from', noun: 'Extractor' },
  { verb: 'answer questions about', third: 'Answers questions about', noun: 'Helper' },
  { verb: 'compare', third: 'Compares', noun: 'Comparer' },
  { verb: 'monitor', third: 'Monitors', noun: 'Monitor' },
  { verb: 'tag', third: 'Tags', noun: 'Tagger' },
];

export const DETAILS = [
  'It explains its reasoning and lists open questions.',
  'It follows the team checklist and flags anything unusual.',
  'It keeps a short log of what it did for each item.',
  'It asks for missing details before it starts.',
  'It writes the result in plain language for non-experts.',
];

export const TEAMS = ['Support', 'Platform', 'Finance', 'Sales', 'Legal', 'People', 'Data', 'Growth', 'Design', 'Security', 'Mobile', 'Web', 'Ops', 'Billing'];

export const TOOLKIT_TYPES = [
  { type: 'jira', title: 'Jira', does: 'create, search and update tickets' },
  { type: 'confluence', title: 'Confluence', does: 'read and write wiki pages' },
  { type: 'github', title: 'GitHub', does: 'read files, open issues and review pull requests' },
  { type: 'gitlab', title: 'GitLab', does: 'read files, open issues and review merge requests' },
  { type: 'slack', title: 'Slack', does: 'read channels and post messages' },
  { type: 'sharepoint', title: 'SharePoint', does: 'find and read documents' },
  { type: 'azure_devops', title: 'Azure DevOps', does: 'manage boards and repositories' },
  { type: 'bitbucket', title: 'Bitbucket', does: 'read repositories and pull requests' },
  { type: 'notion', title: 'Notion', does: 'read and write pages' },
  { type: 'trello', title: 'Trello', does: 'manage cards and lists' },
];

/** Words that do not describe anything. Mixed in as the "weak" descriptions. */
export const WEAK_DESCRIPTIONS = ['Helper', 'Agent', 'Test', 'TODO', 'My agent', 'asdf', 'new pipeline', 'General assistant', 'Misc', 'tbd'];

// Items in other languages: the name and the description are in the language,
// the way a team writes them. `ask` is what a person of that team would type.
export const LANGUAGES = {
  de: [
    { name: 'Rechnungsprüfer', description: 'Prüft Eingangsrechnungen und markiert Abweichungen bei Beträgen und Fristen.', ask: 'Rechnungen prüfen' },
    { name: 'Urlaubsplaner', description: 'Plant Urlaubsanträge des Teams und zeigt Überschneidungen.', ask: 'Urlaub planen' },
    { name: 'Reisekosten Helfer', description: 'Hilft bei der Abrechnung von Reisekosten und fehlenden Belegen.', ask: 'Reisekosten abrechnen' },
  ],
  fr: [
    { name: 'Assistant des notes de frais', description: 'Aide à vérifier les notes de frais et signale les justificatifs manquants.', ask: 'notes de frais' },
    { name: 'Planificateur de réunions', description: 'Propose des créneaux de réunion et prépare un ordre du jour.', ask: 'planifier une réunion' },
    { name: 'Suivi des commandes', description: 'Suit les commandes clients et prévient en cas de retard de livraison.', ask: 'suivi des commandes' },
  ],
  es: [
    { name: 'Gestor de vacaciones', description: 'Gestiona las solicitudes de vacaciones y avisa de solapamientos.', ask: 'solicitudes de vacaciones' },
    { name: 'Revisor de contratos', description: 'Revisa contratos y resalta cláusulas poco habituales.', ask: 'revisar contratos' },
    { name: 'Resumen de reuniones', description: 'Resume reuniones y lista los acuerdos y los responsables.', ask: 'resumir reuniones' },
  ],
  uk: [
    { name: 'Помічник із заявками', description: 'Сортує заявки від клієнтів і визначає їхню терміновість.', ask: 'заявки від клієнтів' },
    { name: 'Перевірка рахунків', description: 'Перевіряє рахунки постачальників і позначає розбіжності в сумах.', ask: 'перевірити рахунки' },
  ],
};
