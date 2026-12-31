// Contrast of the surface (ADR-0001 D50), computed from the stylesheets and the theme's variables, in both themes: every colour the surface
// writes text in stands at 4.5:1 or more on every background the surface paints, every graphic and control boundary at 3:1 or more on the card.
// A colour added to a rule of the surface is judged by this without being listed here. The text of an answer, its citation marks, its sources and
// the notices (D58-D63) are judged the same way, on the colours an answer paints; so are the base components, the shell and its pages (D64, D65).
import { readFileSync } from 'node:fs';
import { describe, expect, it } from 'vitest';

const read = (p: string): string => { try { return readFileSync(new URL(p, import.meta.url), 'utf8'); } catch { return ''; } };
const main = read('../src/styles.css');
const own = read('../src/surface/render/surface.css');
const schedules = read('../src/schedules.css'); // loaded with its page, D133

interface Rule { selector: string; decls: [string, string][] }
/** the innermost rules, comments, at-rules and keyframe steps aside */
const rules = (css: string): Rule[] => [...css.replace(/\/\*[\s\S]*?\*\//g, '').matchAll(/([^{}]+)\{([^{}]*)\}/g)]
  .map(([, selector, body]) => ({ selector: selector.trim(), decls: body.split(';').map((d) => d.split(/:(.*)/s).map((s) => s?.trim()) as [string, string]).filter(([k, v]) => k && v) }))
  .filter((r) => !/^(from|to|\d+%)$/.test(r.selector));
const ofSurface = [...rules(main), ...rules(own)].filter((r) => /\.surface|\.sf-/.test(r.selector));
const root = (selector: string) => Object.fromEntries(rules(main).filter((r) => r.selector === selector).flatMap((r) => r.decls).filter(([k]) => k.startsWith('--')));
const surfaceVars = Object.fromEntries(ofSurface.flatMap((r) => r.decls).filter(([k]) => k.startsWith('--')));
const themes = { light: { ...root(':root'), ...surfaceVars }, dark: { ...root(':root'), ...root(':root[data-theme="dark"]'), ...surfaceVars } };

type RGB = [number, number, number];
function colour(value: string, vars: Record<string, string>): RGB {
  const v = value.trim();
  const hex = /^#([0-9a-f]{3}|[0-9a-f]{6})$/i.exec(v)?.[1];
  if (hex) return [0, 1, 2].map((i) => parseInt(hex.length === 3 ? hex[i] + hex[i] : hex.slice(i * 2, i * 2 + 2), 16)) as RGB;
  const ref = /^var\((--[\w-]+)\)$/.exec(v)?.[1];
  if (ref && vars[ref]) return colour(vars[ref], vars);
  if (v === 'transparent') return colour('var(--card)', vars); // the card is what lies under everything see-through
  const mix = /^color-mix\(in srgb,\s*(var\([^)]*\)|#\w+)\s+(\d+)%,\s*(var\([^)]*\)|#\w+|transparent)\)$/.exec(v);
  if (mix) {
    const a = colour(mix[1], vars), b = colour(mix[3], vars), p = Number(mix[2]) / 100;
    return a.map((x, i) => x * p + b[i] * (1 - p)) as RGB;
  }
  throw new Error(`not a colour this test can read: ${value}`);
}
const luminance = (c: RGB): number => { const [r, g, b] = c.map((x) => { const s = x / 255; return s <= 0.04045 ? s / 12.92 : ((s + 0.055) / 1.055) ** 2.4; }); return 0.2126 * r + 0.7152 * g + 0.0722 * b; };
const ratio = (a: RGB, b: RGB): number => { const [x, y] = [luminance(a), luminance(b)].sort((p, q) => q - p); return (x + 0.05) / (y + 0.05); };

const NONE = /^(inherit|currentColor|transparent|none)$/;
const value = (r: Rule, ...props: string[]) => r.decls.filter(([k, v]) => props.includes(k) && !NONE.test(v)).map(([, v]) => v);
/** the edges of a control, in either spelling: the colour is the last word of the shorthand */
const edge = (r: Rule, name: string) => r.decls.filter(([k, v]) => (k === name || k === `${name}-color`) && !/^0$|none|transparent/.test(v)).map(([, v]) => v.replace(/^\d+px\s+\w+\s+/, ''));
/** a legend's swatch is a graphic, though a background paints it */
const swatch = (r: Rule) => /sf-swatch/.test(r.selector);
/** what is only decoration: the faint reference lines of a chart, the edges of cards and table rows */
const decoration = (r: Rule) => /sf-grid/.test(r.selector);
/** a rule that names its own text colour and background is a pair of its own (a tinted notice) */
const paired = (r: Rule) => value(r, 'color').length > 0 && value(r, 'background').length > 0;
const texts = ofSurface.filter((r) => !paired(r)).flatMap((r) => value(r, 'color').map((v) => [r.selector, v]));
const graphics = ofSurface.filter((r) => !decoration(r)).flatMap((r) => [...value(r, 'fill', 'stroke'), ...(/button|sf-toggle/.test(r.selector) ? edge(r, 'border') : []), ...edge(r, 'outline'), ...(swatch(r) ? value(r, 'background') : [])].map((v) => [r.selector, v]));
const backgrounds = [...new Set(['var(--card)', ...ofSurface.filter((r) => !paired(r) && !swatch(r) && !/skeleton/.test(r.selector)).flatMap((r) => value(r, 'background')).flatMap((v) => (v.includes('gradient(') ? v.match(/var\([^)]*\)/g)! : [v]))])]; // of a gradient, every colour it is made of

describe('contrast', () => {
  it('there is something to judge', () => {
    expect(own).not.toBe('');
    expect(texts.length).toBeGreaterThan(8);
    expect(graphics.length).toBeGreaterThan(5);
    expect(backgrounds.length).toBeGreaterThan(2);
  });
  it('nothing hides a colour from this test: no other spelling of a background, no opacity but the steps of an animation', () => {
    expect(ofSurface.filter((r) => r.decls.some(([k, v]) => k === 'background-color' || k === 'background-image' || k === 'filter' || (k === 'opacity' && v !== '1'))).map((r) => r.selector)).toEqual([]);
  });
  for (const [theme, vars] of Object.entries(themes)) {
    const low = (fg: string, bg: string, min: number) => { const r = ratio(colour(fg, vars), colour(bg, vars)); return r >= min ? [] : [`${fg} on ${bg}: ${r.toFixed(2)}`]; };
    it(`${theme}: text at 4.5:1 on every background of the surface`, () => {
      expect(texts.flatMap(([selector, fg]) => backgrounds.flatMap((bg) => low(fg, bg, 4.5).map((m) => `${selector} ${m}`)))).toEqual([]);
    });
    it(`${theme}: text on a tinted notice at 4.5:1`, () => {
      expect(ofSurface.filter(paired).flatMap((r) => low(value(r, 'color')[0], value(r, 'background')[0], 4.5).map((m) => `${r.selector} ${m}`))).toEqual([]);
    });
    it(`${theme}: graphics and control boundaries at 3:1 on the card`, () => {
      expect(graphics.flatMap(([selector, fg]) => low(fg, 'var(--card)', 3).map((m) => `${selector} ${m}`))).toEqual([]);
    });
  }
});

describe('contrast of an answer', () => {
  const ofAnswer = rules(main).filter((r) => /\.md\b|\.cite|\.codeblock|\.bubble|\.sources|\.notice/.test(r.selector) && !/^:root/.test(r.selector));
  const own = (rs: Rule[]) => Object.fromEntries(rs.flatMap((r) => r.decls).filter(([k]) => k.startsWith('--')));
  const ofDark = rules(main).filter((r) => r.selector.startsWith(':root[data-theme="dark"] '));
  const both = { light: { ...root(':root'), ...own(ofAnswer) }, dark: { ...root(':root'), ...root(':root[data-theme="dark"]'), ...own(ofAnswer), ...own(ofDark) } };
  const words = ofAnswer.filter((r) => !paired(r)).flatMap((r) => value(r, 'color').map((v) => [r.selector, v]));
  const grounds = [...new Set(['var(--card)', ...ofAnswer.filter((r) => !paired(r)).flatMap((r) => value(r, 'background'))])];
  it('there is something to judge, and the text itself is in it', () => {
    expect(words.filter(([s]) => s === '.md')).toHaveLength(1);
    expect(words.length).toBeGreaterThan(5);
    expect(grounds.length).toBeGreaterThan(2);
    expect(ofAnswer.filter(paired).length).toBeGreaterThan(1); // the chips
    expect(ofAnswer.filter((r) => r.decls.some(([k, v]) => ['background-color', 'background-image', 'filter'].includes(k) || (k === 'opacity' && v !== '1'))).map((r) => r.selector)).toEqual([]);
  });
  for (const [theme, vars] of Object.entries(both)) {
    it(`${theme}: every text at 4.5:1 on every background of an answer, a chip's on its own`, () => {
      const low = (s: string, fg: string, bg: string) => { const r = ratio(colour(fg, vars), colour(bg, vars)); return r >= 4.5 ? [] : [`${s} ${fg} on ${bg}: ${r.toFixed(2)}`]; };
      expect([...words.flatMap(([s, fg]) => grounds.flatMap((bg) => low(s, fg, bg))), ...ofAnswer.filter(paired).flatMap((r) => low(r.selector, value(r, 'color')[0], value(r, 'background')[0]))]).toEqual([]);
    });
  }
});

describe('contrast of the card that asks (D106, D126)', () => {
  const ofCard = rules(main).filter((r) => /\.(browse|approval|ask)\b|^\.error$/.test(r.selector));
  const quiet = Object.fromEntries(rules(main).filter((r) => r.selector === 'body').flatMap((r) => r.decls).filter(([k]) => k === '--quiet'));
  const both = { light: { ...root(':root'), ...quiet }, dark: { ...root(':root'), ...root(':root[data-theme="dark"]'), ...quiet } };
  const words = [['the card', 'var(--ink)'], ...ofCard.filter((r) => !paired(r)).flatMap((r) => value(r, 'color').map((v) => [r.selector, v]))];
  const grounds = [...new Set(ofCard.filter((r) => !paired(r)).flatMap((r) => value(r, 'background')))];
  it('there is something to judge: small words, those of an option, what is wrong, the card\'s ground and the address\'s, the warning and the mark of http', () => {
    expect(words.map(([s]) => s)).toEqual(['the card', '.error', '.browse :is(dt, .browse-where)', '.ask small']);
    expect(grounds).toHaveLength(2);
    expect(ofCard.filter(paired).map((r) => r.selector)).toEqual(['.browse-warning', '.browse-plain']);
  });
  for (const [theme, vars] of Object.entries(both)) it(`${theme}: every text at 4.5:1`, () => {
    const low = (s: string, fg: string, bg: string) => { const r = ratio(colour(fg, vars), colour(bg, vars)); return r >= 4.5 ? [] : [`${s} ${fg} on ${bg}: ${r.toFixed(2)}`]; };
    expect([...words.flatMap(([s, fg]) => grounds.flatMap((bg) => low(s, fg, bg))), ...ofCard.filter(paired).flatMap((r) => low(r.selector, value(r, 'color')[0], value(r, 'background')[0]))]).toEqual([]);
  });
});

describe('contrast of the shell and its pages', () => {
  const part = /the base components \(D64\)([\s\S]*)the end of the pages/.exec(main)?.[1] ?? '';
  // the side panel stands with the conversation's rules. The conversation's own controls are left out: they keep what D50 to D63 gave them
  const all = [...rules(`{}${part}`), ...rules(schedules), ...rules(main).filter((r) => /\.chat-(side|list|item)|\.tool-(head|state\.running)|a\.button/.test(r.selector))].filter((r) => !/^:where\(\.(transcript, \.)?composer\)/.test(r.selector));
  const top = (r: Rule) => /^(\.shell > )?header\b|^\.(brand|who)\b/.test(r.selector); // white on the dark bar
  const vars = Object.fromEntries(rules(main).filter((r) => r.selector === 'body').flatMap((r) => r.decls).filter(([k]) => k.startsWith('--')));
  const darkVars = Object.fromEntries(rules(main).filter((r) => r.selector === ':root[data-theme="dark"] body').flatMap((r) => r.decls));
  const both = { light: { ...root(':root'), ...vars }, dark: { ...root(':root'), ...root(':root[data-theme="dark"]'), ...vars, ...darkVars } };
  const words = all.filter((r) => !paired(r)).flatMap((r) => value(r, 'color').map((v) => ({ s: r.selector, fg: v, on: top(r) ? ['var(--navy)'] : ['var(--bg)', 'var(--card)', 'var(--soft)'] })))
    // --muted is .muted's, which the pages and the side panel darken
    .filter((w) => w.s !== '.muted');
  const pairs = all.filter(paired).map((r) => ({ s: r.selector, fg: value(r, 'color')[0], on: [value(r, 'background')[0]] }));
  /** the words of a segment stand on the ground of their group, the names of an open page's neighbours on the card */
  const segments = value(rules(main).find((r) => r.selector === '.tabs') ?? { selector: '', decls: [] }, 'background').map((on) => ({ s: '.tabs button', fg: 'var(--quiet)', on: [on] }));
  const lines = all.flatMap((r) => (/^(button\.secondary|input, select, textarea|\.shell > nav button\[aria-current\]|header select|button)$/.test(r.selector) ? edge(r, 'border') : []).concat(edge(r, 'outline').filter((v) => !v.includes('transparent'))).map((v) => ({ s: r.selector, fg: v, on: [top(r) ? 'var(--navy)' : 'var(--card)'] })));
  it('there is something to judge: buttons, badges, segments, a table\'s head, the controls\' edges', () => {
    for (const s of ['button', 'button.secondary', '.table th', '.tabs button[aria-selected="true"]', '.empty', '.toast.success', '.badge', 'header select']) expect(pairs.map((p) => p.s), s).toContain(s);
    for (const s of ['button.ghost', '.chat-item-meta', '.meta', '.shell > nav button']) expect([...words, ...pairs].map((p) => p.s), s).toContain(s);
    expect(pairs.map((p) => p.s)).toContain('.state.running');
    expect(colour('var(--run)', both.light)).not.toEqual(colour('var(--accent)', both.light)); // the light accent reads as the neutral badge
    expect(pairs.filter((p) => /\.state/.test(p.s)).length).toBeGreaterThan(3);
    expect(lines.length).toBeGreaterThan(5);
    expect(segments).toHaveLength(1);
  });
  it('nothing hides a colour: no other spelling of a background, no opacity', () => {
    expect(all.filter((r) => r.decls.some(([k, v]) => ['background-color', 'background-image', 'filter'].includes(k) || (k === 'opacity' && v !== '1'))).map((r) => r.selector)).toEqual([]);
  });
  for (const [theme, v] of Object.entries(both)) {
    const low = (list: { s: string; fg: string; on: string[] }[], min: number) => list.flatMap(({ s, fg, on }) => on.flatMap((bg) => { const r = ratio(colour(fg, v), colour(bg, v)); return r >= min ? [] : [`${s} ${fg} on ${bg}: ${r.toFixed(2)}`]; }));
    it(`${theme}: text at 4.5:1 on every ground of a page, and on its own`, () => expect(low([...words, ...pairs, ...segments], 4.5)).toEqual([]));
    it(`${theme}: the edges of controls, the line of the open page and the focus at 3:1`, () => expect(low(lines, 3)).toEqual([]));
  }
});
