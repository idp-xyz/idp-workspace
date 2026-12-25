import { memo } from 'react';
import { lengthOf, visible } from './agent/browse.ts';
import type { Opening } from './agent/browse.ts';

// The address a waiting call would open, on the card where the member allows it or not (ADR-0001 D105-D108). Nothing is cut and nothing waits behind a
// button; every string is text, in a paragraph of its own direction. The data-testid names are the platform's browser test's.

export const Written = ({ s, id, hook }: { s: string; id?: string; hook?: string }) => <bdi dir="ltr" id={id} data-testid={hook}>{visible(s)}</bdi>;
export const EMPTY = '（空）';

/** id names the two elements that describe the button: the warning (`<id>w`) and the host (`<id>h`). Drawn again only when the address changes: the card counts the seconds */
export const BrowseCard = memo(function BrowseCard({ opening, id }: { opening: Opening; id: string }) {
  const { host, address, encrypted, read, chosen, parts } = opening;
  const warning = parts ? '这个地址是智能体在读过内部数据之后写的。下面每一项都会发给这个网站，看清楚再允许。'
    : chosen && '这个地址是网页给的，由智能体在读过内部数据之后挑出来。挑哪一个，也能把内部的内容透露给这个网站：如果它按数字或字母一个接一个地来问，请拒绝。';
  return (
    <div className="browse">
      {warning && <p className="browse-warning" id={`${id}w`} data-testid="browse-origin-warning">{warning}</p>}
      <dl>
        <dt>网站</dt>
        <dd className="browse-host"><Written s={host} id={`${id}h`} hook="browse-host" />{!encrypted && <> <span className="browse-plain">不加密</span></>}</dd>
        <dt>完整地址</dt>
        <dd><Written s={address} hook="browse-address" /></dd>
      </dl>
      {parts && (
        <div data-testid="browse-parts">
          <p>共 {parts.length} 项，{lengthOf(parts)} 个字符</p>
          <ul>
            {parts.map((p, i) => (
              <li key={i}>
                <span className="browse-where">{p.where}</span>{' '}
                <span>
                  {p.name !== undefined && (p.name ? <Written s={p.name} /> : EMPTY)}
                  {p.name !== undefined && p.text !== undefined && ' = '}
                  {p.text !== undefined && (p.text ? <Written s={p.text} /> : EMPTY)}
                </span>
              </li>
            ))}
          </ul>
        </div>
      )}
      <p>
        {read ? '它会用一个没有登录的浏览器打开这一页，只打开这一页。' : '它会用一个没有登录的浏览器打开这个网站，并在这个网站里翻页，至多 60 分钟。'}
        如果这个地址里带着登录用的或一次性的令牌，打开它就等于用了它，之后页面上的内容会留在这段对话里。
      </p>
    </div>
  );
});
