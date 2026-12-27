// What the agent asks the member, and what became of it (ADR-0001 D126; docs/adr/member-questions-design.md of the platform, section 3). The arguments of
// the call are read to the letter: what does not fit has no card, for the member would answer something else than idp-host asked. Pure functions;
// QuestionCard.tsx draws what they say.

export type QuestionType = 'choice' | 'choices' | 'text' | 'number' | 'date';
export interface Question { question: string; type: QuestionType; options: { label: string; description?: string }[]; optional: boolean }
/** what the member has put in for one question so far; text is kept when 其他 is left again */
export interface Given { chosen: number[]; other: boolean; text: string }
export type Outcome = { outcome: 'answered'; answers: { selected: string[]; text: string }[] } | { outcome: 'replied'; reply: string } | { outcome: 'skipped' | 'expired' };

const TYPES = ['choice', 'choices', 'text', 'number', 'date'];
export const choosing = (type: QuestionType): boolean => type === 'choice' || type === 'choices';

const unclear = (): never => { throw new Error('not a question this card understands'); };
const text = (v: unknown, most: number): string => (typeof v === 'string' && [...v].length <= most ? v : unclear());
const words = (v: unknown, most: number): string => (text(v, most).trim() ? (v as string) : unclear());
const list = (v: unknown, least: number, most: number): unknown[] => (Array.isArray(v) && v.length >= least && v.length <= most ? v : unclear());
/** an object with no other key than these; the ones that must be there are read as what they must be */
function keyed(v: unknown, ...keys: string[]): Record<string, unknown> {
  return Object.keys(v as object).every((k) => keys.includes(k)) ? (v as Record<string, unknown>) : unclear();
}

/** the questions of a call of member__ask, or null when anything of them is not as the interface has it */
export function readQuestions(args: string): Question[] | null {
  try {
    return list(keyed(JSON.parse(args), 'questions').questions, 1, 4).map((v) => {
      const q = keyed(v, 'question', 'type', 'options', 'optional');
      const type = TYPES.includes(q.type as string) ? (q.type as QuestionType) : unclear();
      if (choosing(type) !== 'options' in q || !['undefined', 'boolean'].includes(typeof q.optional)) unclear();
      const options = 'options' in q ? list(q.options, 2, 8).map((x) => {
        const o = keyed(x, 'label', 'description');
        return { label: words(o.label, 80), ...(o.description === undefined ? {} : { description: text(o.description, 200) }) };
      }) : [];
      if (new Set(options.map((o) => o.label.trim())).size < options.length) unclear();
      return { question: words(q.question, 300), type, options, optional: q.optional === true };
    });
  } catch { return null; }
}

/** what the result of the call says became of the questions, or null when it does not say it as the interface has it, or not of these */
export function readOutcome(result: string, questions: Question[]): Outcome | null {
  try {
    const r = JSON.parse(result) as Record<string, unknown>;
    switch (r.outcome) {
      case 'answered':
        return { outcome: 'answered', answers: list(r.answers, questions.length, questions.length).map((v) => {
          const { selected = [], text: own = '' } = v as Record<string, unknown>;
          return { selected: list(selected, 0, 8).map((s) => text(s, 80)), text: text(own, 1000) };
        }) };
      case 'replied': return { outcome: 'replied', reply: text(r.reply, 4000) };
      case 'skipped': case 'expired': return { outcome: r.outcome };
      default: return null;
    }
  } catch { return null; }
}

/** what is wrong with the answer to a question, in the member's words; '' when it can go */
export function checkAnswer(q: Question, { chosen, other, text: typed }: Given): string {
  const own = typed.trim();
  if (choosing(q.type)) return other && !own ? '写上你的答案，或者改选别的' : other || chosen.length || q.optional ? '' : '这一题还没有回答';
  if (!own) return q.optional ? '' : '这一题还没有回答';
  return q.type === 'number' && !(/^-?\d+(\.\d+)?$/.test(own) && Number.isFinite(Number(own))) ? '这里要填一个数字，例如 1200 或 3.5' : '';
}

/** the answer as idp-host takes it: the numbers of the options, and the words where they count */
export function toAnswer(q: Question, { chosen, other, text: typed }: Given): { selected?: number[]; text?: string } {
  const own = other || !choosing(q.type) ? typed.trim() : '';
  return { ...(chosen.length ? { selected: [...chosen].sort() } : {}), ...(own ? { text: own } : {}) };
}
