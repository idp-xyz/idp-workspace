import { memo } from 'react';
import { EMPTY, Written } from './BrowseCard.tsx';
import { linesOf, quotable } from './agent/forms.ts';
import type { Field, Submission } from './agent/forms.ts';

// The web form a waiting call would submit, on the card where the member allows it or not (ADR-0001 D110-D117). Everything that will be sent is here and
// nothing is cut; only what the page carries itself is folded, and counted where it is. What the page or the agent wrote is text in a paragraph of its own
// direction, the card's own words are never inside one, and where one ends is seen: by a line under it, or beside it. The data-testid names are the platform's
// browser test's.

const Said = ({ s }: { s: string }) => (s ? <span className="browse-said"><Written s={s} /></span> : <>{EMPTY}</>);
/** a name the page gave: the quotes are the card's */
const Named = ({ s }: { s: string }) => (s ? <>“<Said s={quotable(s)} />”</> : <>{EMPTY}</>);

const Really = ({ s }: { s: string }) => <><span className="browse-where">实际发出</span> <Said s={s} /></>;

const Row = ({ field, hook }: { field: Field; hook?: string }) => (
  <li className="browse-field" data-testid={hook}>
    <div><Named s={field.label} /></div>
    {field.values.map(({ text, sends, origin }, i) => (
      <div key={i} className="browse-sent">
        {text === undefined ? <div>勾上了</div> : (
          <div className="browse-text">
            {text === '' ? EMPTY : linesOf(text).map((l, j) => (
              <div key={j}>{typeof l === 'number' ? <span className="browse-where">（空 {l} 行）</span> : <Written s={l} />}</div>
            ))}
          </div>
        )}
        {sends !== undefined && <div><Really s={sends} /></div>}
        {origin && <div className={origin.careful ? 'browse-warning' : 'browse-where'} data-testid="form-origin">{origin.words}</div>}
      </div>
    ))}
  </li>
);

/** the elements that describe the button: what warns, the host, and how much is sent. Whoever goes straight to the button hears them too */
export const describes = (form: Submission, id: string): string => (
  [form.read && 'w', form.repeat && 'r', 'h', 'n'].filter(Boolean).map((e) => `${id}${e}`).join(' '));

/** Drawn again only when the form changes: the card counts the seconds */
export const FormCard = memo(function FormCard({ form, id }: { form: Submission; id: string }) {
  const { fields, careful, blank, blankMore, preset, added, addedMore } = form;
  return (
    <div className="browse">
      {form.read && (
        <p className="browse-warning" id={`${id}w`} data-testid="form-warning">这次运行读过内部数据。下面每一项都会发给这个网站，看清楚再允许。</p>
      )}
      {form.repeat && (
        <p className="browse-warning" id={`${id}r`} data-testid="form-repeat">
          你今天已经向这个网站提交过同样的内容{form.repeat === 'unknown' && '，上次的结果不明'}。
        </p>
      )}
      <dl>
        <dt>发给这个网站</dt>
        <dd className="browse-host"><Written s={form.host} id={`${id}h`} hook="form-host" /></dd>
        <dt>完整地址{form.query && '（下面的内容会接在它后面）'}</dt>
        <dd><Written s={form.address} hook="form-address" /></dd>
        <dt>表单所在的页面</dt>
        <dd><Written s={form.page} hook="form-page" /></dd>
        {form.title !== undefined && <><dt>表单的名字</dt><dd><Named s={form.title} /></dd></>}
        {form.button !== undefined && <><dt>按下的按钮</dt><dd><Named s={form.button.label} />{form.button.sends !== undefined && <> <Really s={form.button.sends} /></>}</dd></>}
      </dl>
      <div>
        <p id={`${id}n`}>{fields.length ? `会发出去 ${fields.length} 项${careful ? `，其中 ${careful} 项请当心` : ''}：` : '没有一项填了内容。'}</p>
        {fields.length > 0 && <ul>{fields.map((f, i) => <Row key={i} field={f} hook="form-field" />)}</ul>}
      </div>
      {blank.length > 0 && (
        <dl>
          <dt>留空的 {blank.length + blankMore} 项</dt>
          <dd>
            {blank.map((s, i) => <span key={i}>{i > 0 && '、'}<Named s={s} /></span>)}
            {blankMore > 0 && `，还有 ${blankMore} 项没有列出名字`}
          </dd>
        </dl>
      )}
      {preset.length > 0 && (
        <div data-testid="form-preset">
          <p>网页预先选好的 {preset.length} 项，也会发出去：</p>
          <ul>{preset.map((f, i) => <Row key={i} field={f} />)}</ul>
        </div>
      )}
      {added.length > 0 && (
        <details data-testid="form-added">
          <summary>另外还会发出去 {added.length + addedMore} 项。这些是网页带的。多步的表单里，可能有你上一步填过的内容。</summary>
          <ul>
            {added.map((a, i) => (
              <li key={i} className="browse-field">
                <div>
                  <Named s={a.name} />
                  {a.length === undefined ? <> = <Said s={a.value!} /></> : `（${a.length.toLocaleString('en-US')} 个字符，没有显示）`}
                </div>
              </li>
            ))}
          </ul>
          {addedMore > 0 && <p>还有 {addedMore} 项没有列出，它们也会发出去。</p>}
        </details>
      )}
      <p>
        允许之后，会把上面的内容提交给这个网站一次，撤不回来。浏览器会带上这个网站之前给它的 cookie。字段名是网页写的。有些网站上谁都能放表单，收到的人是放表单的人。
      </p>
    </div>
  );
});
