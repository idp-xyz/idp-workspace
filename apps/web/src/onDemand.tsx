// A page that is loaded when it is first opened (ADR-0001 D133): what only it needs is not in what every member loads at start. One that cannot be loaded says so.
import { Suspense, lazy } from 'react';
import type { ComponentType } from 'react';

const Failed = () => <p className="error" role="alert">这个页面没能加载，请刷新后再试。</p>;

export function onDemand<P extends object>(load: () => Promise<{ default: ComponentType<P> }>): (props: P) => React.JSX.Element {
  const Page = lazy<ComponentType<P>>(() => load().catch(() => ({ default: Failed })));
  return (props) => <Suspense fallback={<p className="muted" role="status">加载中…</p>}><Page {...props} /></Suspense>;
}
