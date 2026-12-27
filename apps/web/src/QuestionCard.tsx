import { Fragment, useId, useMemo, useRef, useState } from 'react';
import type { FormEvent, ReactNode } from 'react';
import type { QuestionAnswer } from './api.ts';
import { Written } from './BrowseCard.tsx';
import type { ToolStep } from './agent/events.ts';
import { checkAnswer, choosing, readOutcome, readQuestions, toAnswer } from './agent/questions.ts';
import type { Given, Outcome, Question } from './agent/questions.ts';
import { useLeft } from './useLeft.ts';

// What the agent asks the member (ADR-0001 D126): a form while the run waits, then what was asked and answered, live as in the history. The agent wrote the
// questions, and a page it has read may have talked it into them: every string of theirs is text, never a link or markup, and the card's own words say who
// wrote them. The data-testid names are the platform's browser test's.

export interface QuestionCardProps {
  call: ToolStep;
  /** the plain tool card, for a call that is not as the interface has it */
  plain: ReactNode;
  /** null when idp-host has the answer; else why not, in the member's words */
  onAnswer(body: QuestionAnswer): Promise<string | null>;
}

const OTHER = '其他（自己写）';
const NONE: Given = { chosen: [], other: false, text: '' };

/** line by line, for a line break is no character to write out */
const Lines = ({ s }: { s: string }) => <>{s.split('\n').map((l, i) => <Fragment key={i}>{i > 0 && <br />}<Written s={l} /></Fragment>)}</>;

export function QuestionCard({ call, plain, onAnswer }: QuestionCardProps) {
  const questions = useMemo(() => readQuestions(call.args), [call.args]);
  const outcome = useMemo(() => (questions && call.result !== undefined ? readOutcome(call.result, questions) : undefined), [questions, call.result]);
  if (!questions || outcome === null) return plain;
  const asking = call.state === 'asking';
  const what = outcome?.outcome ?? (call.state === 'done' ? 'answered' : call.state === 'expired' ? 'expired' : undefined);
  const [state, tone] = asking ? ['等你回答', 'pending'] : what === 'expired' ? ['已过期', 'expired'] : what === 'skipped' ? ['没有回答', ''] : what ? ['已回答', 'done'] : ['未回答', ''];
  return (
    <div className="tool ask">
      <div className="tool-head">
        <span className="tool-icon" aria-hidden="true"><svg width={14} height={14} viewBox="0 0 16 16"><path d="M5.5 5.8a2.5 2.5 0 1 1 3.6 2.3c-.8.4-1.1.9-1.1 1.8M8 12.9v.1" /></svg></span><span className="tool-name">向你提问</span><span className={`tool-state ${tone}`}>{state}</span>
      </div>
      <div className="tool-body">{asking ? <Form questions={questions} expiresAt={call.expiresAt} onAnswer={onAnswer} /> : <Summary questions={questions} outcome={outcome} state={state} />}</div>
    </div>
  );
}

function Form({ questions, expiresAt, onAnswer }: { questions: Question[]; expiresAt?: string; onAnswer: QuestionCardProps['onAnswer'] }) {
  const { left, clock } = useLeft(expiresAt);
  const [given, setGiven] = useState<Given[]>(() => questions.map(() => NONE));
  const [tried, setTried] = useState(false);
  const [busy, setBusy] = useState(false);
  const [problem, setProblem] = useState<string | null>(null);
  const form = useRef<HTMLFormElement>(null);
  const id = useId();
  const wrong = questions.map((q, i) => checkAnswer(q, given[i]));
  const put = (i: number, patch: Partial<Given>) => setGiven((all) => all.map((g, k) => (k === i ? { ...g, ...patch } : g)));
  const send = async (body: QuestionAnswer) => { setBusy(true); setProblem(null); setProblem(await onAnswer(body)); setBusy(false); };
  const submit = (e: FormEvent) => {
    e.preventDefault();
    setTried(true);
    const first = wrong.findIndex(Boolean);
    if (first < 0) return void send({ answers: questions.map((q, i) => toAnswer(q, given[i])) });
    form.current!.querySelectorAll('fieldset')[first].querySelector<HTMLElement>(given[first].other ? '[data-testid=question-input]' : 'input, textarea')?.focus();
  };
  const over = busy || left === 0;
  return (
    <form ref={form} className="approval" aria-label="智能体在问你" data-testid="question-card" noValidate onSubmit={submit}>
      <p><strong>智能体有 {questions.length} 个问题要问你。</strong>{left !== null && (left > 0 ? ` 请在 ${clock} 内回答，过后它会自己决定。` : ' 时间到了，它会自己决定。')}</p>
      {questions.map((q, i) => {
        const { chosen, other, text } = given[i], error = tried ? wrong[i] : '', many = q.type === 'choices', name = `${id}${i}`;
        const typed = { 'data-testid': 'question-input', value: text, 'aria-invalid': !!error, maxLength: 1000, onChange: (e: { target: { value: string } }) => put(i, { text: e.target.value }) };
        return (
          <fieldset key={i} data-testid="question-item" aria-describedby={error ? `${name}e` : undefined}>
            <legend id={`${name}q`}><Lines s={q.question} />{q.optional && <small>（可以不答）</small>}</legend>
            {q.options.map((o, k) => (
              <label key={k} data-testid="question-option">
                <input type={many ? 'checkbox' : 'radio'} name={name} checked={chosen.includes(k)}
                  onChange={() => put(i, many ? { chosen: chosen.includes(k) ? chosen.filter((n) => n !== k) : [...chosen, k] } : { chosen: [k], other: false })} />
                <span><Lines s={o.label} />{o.description && <small><Lines s={o.description} /></small>}</span>
              </label>
            ))}
            {choosing(q.type) && (
              <label data-testid="question-other">
                <input type={many ? 'checkbox' : 'radio'} name={name} checked={other} onChange={() => put(i, many ? { other: !other } : { chosen: [], other: true })} /><span>{OTHER}</span>
              </label>
            )}
            {other ? <input {...typed} aria-label={OTHER} />
              : q.type === 'text' ? <textarea {...typed} rows={2} aria-labelledby={`${name}q`} />
                : !choosing(q.type) && <input {...typed} aria-labelledby={`${name}q`} {...(q.type === 'date' ? { type: 'date', max: '9999-12-31' } : { type: 'text', inputMode: 'decimal' as const })} />}
            {error && <p className="error" id={`${name}e`} data-testid="question-error">{error}</p>}
          </fieldset>
        );
      })}
      <p><small>问题是智能体写的。不要在这里填密码、验证码、银行卡或证件号码。</small></p>
      {problem && <p className="error" role="alert" data-testid="question-problem">{problem}</p>}
      <div className="actions">
        <button type="submit" disabled={over} data-testid="question-submit">回答</button>
        <button type="button" className="secondary" disabled={over} data-testid="question-skip" onClick={() => void send({ skip: true })}>不回答，让它自己决定</button>
      </div>
    </form>
  );
}

/** what was asked and what the member said to it; without an outcome, that the run has none, or that the member's answer has not come back yet */
function Summary({ questions, outcome, state }: { questions: Question[]; outcome?: Outcome; state: string }) {
  const answers = outcome?.outcome === 'answered' ? outcome.answers : undefined;
  return (
    <div data-testid="question-summary">
      <dl>
        {questions.map((q, i) => (
          <div key={i}>
            <dt><Lines s={q.question} /></dt>
            {answers && (
              <dd>
                {answers[i].selected.map((s, k) => <Fragment key={k}>{k > 0 && '、'}<Lines s={s} /></Fragment>)}
                {answers[i].text && <>{answers[i].selected.length > 0 && '、'}{choosing(q.type) && '其他：'}<Lines s={answers[i].text} /></>}
                {!answers[i].text && !answers[i].selected.length && <span className="muted">没有回答</span>}
              </dd>
            )}
          </div>
        ))}
      </dl>
      {!answers && <p>{outcome?.outcome === 'replied' ? <>你说：<Lines s={outcome.reply} /></> : outcome?.outcome === 'skipped' ? '没有回答，让它自己决定。' : outcome ? '到时间还没有回答，它自己决定了。' : state}</p>}
    </div>
  );
}

export default QuestionCard;
