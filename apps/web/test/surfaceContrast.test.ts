// Contrast of the surface (ADR-0001 D50), computed from the stylesheets and the theme's variables, in both themes: every colour the surface
// writes text in stands at 4.5:1 or more on every background the surface paints, every graphic and control boundary at 3:1 or more on the card.
// A colour added to a rule of the surface is judged by this without being listed here. The text of an answer, its citation marks, its sources and
// the notices (D58-D63) are judged the same way, on the colours an answer paints.
import { readFileSync } from 'node:fs';
import { describe, expect, it } from 'vitest';

const read = (p: string): string => { try { return readFileSync(new URL(p, import.meta.url), 'utf8'); } catch { return ''; } };
const main = read('../src/styles.css');
const own = read('../src/surface/render/surface.css');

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
