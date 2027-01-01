// Whether an answer of the model asks the person for something. An answer that
// started nothing and asks is not the end of the job: the simulated person
// replies, as a real one would.
//
// The rule reads the whole answer, because a model often goes on after its
// question ("Could you paste the text? Once I have it, I will start.") or asks
// without a question mark ("I need the order number from you."). It is one of:
//   1. a question mark at the end of a sentence;
//   2. a request to give something, in the languages of the catalogue;
//   3. an offer to start something that waits for a yes.
// Text that is not the model's own voice (code, quotes) is left out. An offer to
// rewrite the answer ("if you'd like another tone, say the word") is not one.

const start = '(?<![\\p{L}\\p{N}])';
const end = '(?![\\p{L}\\p{N}])';
const phrase = (source) => new RegExp(`${start}(?:${source})${end}`, 'iu');

const REQUESTS = [
  // English
  phrase("please (?:share|paste|provide|send|give|tell|attach|upload|confirm|specify|let me know)"),
  phrase("I(?:['’]ll|['’]d| will| would)?(?: still| also| just)? need(?! to)"),
  phrase('(?:give|send|tell|show) (?:me|us) (?:the|your|which|what|where|when|who|how|more|some|these|those)'),
  phrase('once (?:you|I) (?:have|share|send|paste|provide|give)'),
  phrase('(?:details|information|inputs?) (?:are|is) (?:still )?missing'),
  // German
  phrase('(?:brauche|benötige|bräuchte) ich'),
  phrase('ich (?:brauche|benötige|bräuchte)'),
  phrase('(?:teile?|nenne?|gib|schicke?|sende?|sag) mir'),
  phrase('(?:teilen|nennen|geben|schicken|senden|sagen) Sie (?:mir|uns)'),
  // French
  phrase("(?:j['’]ai|j['’]aurais|j['’]aurai) besoin"),
  phrase("(?:merci de|veuillez) (?:me |m['’])?(?:fournir|envoyer|indiquer|préciser|partager|coller|donner|confirmer)"),
  phrase('(?:indique|envoie|donne|précise|partage|colle|dis|indiquez|envoyez|donnez|précisez|partagez|collez|dites)-moi'),
  // Spanish
  phrase('necesit(?:o|aría)(?! hacer)'),
  phrase('por favor,? (?:comparte|comparta|envía|envíe|pega|pegue|indica|indique|confirma|confirme)'),
  phrase('(?:dime|dígame|envíame|envíeme|compárteme|indícame|indíqueme|pásame)'),
  // Ukrainian
  phrase('мені (?:ще )?потріб(?:ен|на|не|ні)'),
  phrase('(?:надішли|надішліть|надай|надайте|вкажи|вкажіть|скажи|скажіть|встав|вставте|поділися|поділіться)'),
];

const OFFERS = [
  phrase("(?:if you(?:['’]d| would)? (?:like|want|prefer)|if you say so|say the word|just confirm)[^.!?\\n]*? (?:launch|start|run)"),
  phrase('wenn (?:du|Sie)[^.!?\\n]*? (?:starte|starten|ausführen)'),
  phrase('si (?:vous|tu)[^.!?\\n]*? (?:lancer|lance|démarrer|exécuter)'),
  phrase('si (?:quieres|quiere|lo desea)[^.!?\\n]*? (?:iniciar|inicio|ejecutar|lanzar)'),
  phrase('якщо (?:хочеш|хочете|бажаєте)[^.!?\\n]*? (?:запущу|запустити)'),
];

const QUESTION = /[?？؟](?=[\s)\]*_"'`»”.,;:]|$)/u;

/** The model's own words: no code, no quoted line, no quotation. */
const ownWords = (answer) => answer
  .replace(/```[\s\S]*?(?:```|$)/g, ' ')
  .replace(/^\s*>.*$/gm, ' ')
  .replace(/"[^"\n]{0,300}"|“[^”\n]{0,300}”|„[^“”\n]{0,300}[“”]|«[^»\n]{0,300}»|`[^`\n]{0,300}`/g, ' … ');

export function asksQuestion(answer) {
  const said = ownWords(answer);
  return QUESTION.test(said) || [...REQUESTS, ...OFFERS].some((pattern) => pattern.test(said));
}
