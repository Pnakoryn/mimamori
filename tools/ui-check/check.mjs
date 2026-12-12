// SPDX-License-Identifier: GPL-3.0-or-later

// The browser checks of `make ui-check` (docs/UI.md, "Checks"): every page of the dev instance at
// <base-url>, in the dark and the light theme, 390, 720, 900 and 1280 px wide, for
//   1. page-level horizontal scroll,
//   2. console errors, uncaught page errors, failed same-origin requests and CSP violations,
//   3. axe-core violations of the WCAG 2.1 A and AA rules.
// The page list is derived, not kept by hand: the dev build's route table (/styleguide/routes)
// gives every GET pattern, the ones without a parameter are the start pages, and the links of the
// pages reach the rest. A GET route that no page links to fails the run.
//
// Usage: node check.mjs <base-url>   (scripts/ui-check.sh starts the instance and calls this)
// Exit status: 0 no finding, 1 findings, 2 the check could not run.

// The axe rules not run, each with the reason. This is the only place a rule may be disabled.
const DISABLED_RULES = [
  // { id: 'rule-id', reason: 'why it does not apply here' },
];

// The GET routes no link of a page reaches, each with the reason; `url`, where given, is checked as
// a page anyway. A route listed here that a page does link to, or that is no longer in the route
// table, is a finding: the list stays exact.
const NOT_LINKED = [
  { pattern: 'GET /approval-link/{token}', reason: 'the signed link is only sent in a notification; its pages are tested in internal/web' },
  { pattern: 'GET /torrents', reason: 'routed only while the built-in torrent client is the download client; the demo uses qBittorrent' },
  { pattern: 'GET /covers/anilist/{id}', reason: 'only /season links it, once a cover is fetched; AniList is not reachable in the check' },
];

// The query parameters that choose another page rather than filter one (the wizard's step, the
// calendar's and series list's view, the series page's tab, the approvals' decided list).
const VIEW_PARAMS = ['step', 'view', 'tab', 'show'];

const THEMES = ['dark', 'light'];
// 720 and 900 too: the layouts that broke in the Modern Web Guidance audit did between 640 and 1000 px.
const WIDTHS = [390, 720, 900, 1280];
const HEIGHT = 900;
const AXE_TAGS = ['wcag2a', 'wcag2aa', 'wcag21a', 'wcag21aa'];

function stop(sentence) {
  console.error(`ui-check: ${sentence}`);
  process.exit(2);
}

const base = process.argv[2];
if (!base) stop('usage: node check.mjs <base-url> [<login-base-url>]');
const origin = new URL(base).origin;
// A second instance with a password set: only its /login pages are checked, there is no crawl.
const loginOrigin = process.argv[3] ? new URL(process.argv[3]).origin : null;

let launch, AxeBuilder;
try {
  ({ launch } = await import('./browser.mjs'));
  ({ default: AxeBuilder } = await import('@axe-core/playwright'));
} catch {
  stop('the dependencies are missing: run `npm ci` in tools/ui-check (it needs the npm registry).');
}

// --- the route table and the page list -----------------------------------------------------------

// A Go ServeMux pattern ("GET /series/{id}") as a matcher of a path.
function compile(pattern) {
  const p = pattern.slice(pattern.indexOf(' ') + 1);
  let re = '';
  for (const part of p.split(/(\{[^}]*\})/)) {
    if (part === '{$}') re += '$';
    else if (/^\{.*\.\.\.\}$/.test(part)) re += '.*';
    else if (part.startsWith('{')) re += '[^/]+';
    else re += part.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
  }
  if (!p.endsWith('/') && !p.endsWith('{$}') && !p.endsWith('...}')) re += '$';
  return { pattern, re: new RegExp('^' + re), wild: (p.match(/\{/g) || []).length, len: p.length };
}

async function waitHealthy(o) {
  for (let i = 0; i < 60; i++) {
    try {
      if ((await fetch(o + '/healthz')).ok) return;
    } catch { /* not up yet */ }
    await new Promise((r) => setTimeout(r, 500));
  }
  stop(`the dev instance at ${o} did not answer /healthz within 30 s.`);
}

await waitHealthy(origin);
if (loginOrigin) await waitHealthy(loginOrigin);
const routesRes = await fetch(origin + '/styleguide/routes').catch((e) => stop(`${origin}/styleguide/routes did not answer (${e.cause?.code || e.message}).`));
if (!routesRes.ok) stop(`${origin}/styleguide/routes answered ${routesRes.status}: is this the dev build (make dev, build tag dev)?`);
const routes = (await routesRes.text()).split('\n').filter(Boolean).map(compile);

// The route a path belongs to: the most specific of those that match (fewest wildcards, then longest).
function routeOf(pathname) {
  const m = routes.filter((r) => r.re.test(pathname));
  m.sort((a, b) => a.wild - b.wild || b.len - a.len);
  return m[0];
}

// One page per route and view: /series/1 and /series/2 are the same page, /setup?step=2 is not /setup?step=3.
function keyOf(u) {
  const r = routeOf(u.pathname);
  if (!r) return null;
  const view = VIEW_PARAMS.filter((p) => u.searchParams.has(p)).map((p) => `${p}=${u.searchParams.get(p)}`);
  return view.length ? `${r.pattern}?${view.join('&')}` : r.pattern;
}

const findings = [];
const reached = new Set(); // route patterns some request reached
const pages = new Map(); // key -> URL of a full HTML page
const seen = new Set();
const queue = [];

function enqueue(u, seed = false) {
  const k = keyOf(u);
  if (k === null || seen.has(k)) return;
  seen.add(k);
  queue.push({ u, k, seed });
}

// A route without a parameter is a start page; one that needs a query parameter or a setting
// (/settings/mode?mode=…) answers an error there, which is no finding: a link must reach it.
async function crawl() {
  while (queue.length) {
    const { u, k, seed } = queue.shift();
    let res;
    try {
      res = await fetch(u);
    } catch (e) {
      stop(`the dev instance stopped answering at ${u.pathname}${u.search} (${e.cause?.code || e.message}).`);
    }
    const final = new URL(res.url);
    if (!res.ok) {
      if (seed) seen.delete(k);
      else findings.push(`crawl ${u.pathname}${u.search}: answered ${res.status}`);
      continue;
    }
    reached.add(routeOf(u.pathname).pattern);
    if (final.origin === origin && routeOf(final.pathname)) reached.add(routeOf(final.pathname).pattern);
    if (!(res.headers.get('content-type') || '').startsWith('text/html')) continue;
    const body = await res.text();
    if (!/^\s*<!doctype html>/i.test(body)) continue; // an htmx partial: checked inside its page
    const fk = keyOf(final);
    if (fk !== null && !pages.has(fk)) pages.set(fk, final);
    for (const m of body.matchAll(/\s(?:href|src)="([^"]*)"/g)) {
      const link = new URL(m[1].replaceAll('&amp;', '&'), final);
      link.hash = '';
      if (link.origin === origin) enqueue(link);
    }
  }
}

for (const r of routes) {
  if (r.wild === 0) enqueue(new URL(r.pattern.slice(r.pattern.indexOf(' ') + 1).replace('{$}', ''), origin), true);
}
await crawl();
const linked = new Set(reached);
for (const n of NOT_LINKED) if (n.url) enqueue(new URL(n.url, origin));
await crawl();

for (const r of routes) {
  const listed = NOT_LINKED.find((n) => n.pattern === r.pattern);
  if (!reached.has(r.pattern) && !listed) {
    findings.push(`route ${r.pattern}: no page links to it; link it, or add it to NOT_LINKED in tools/ui-check/check.mjs with the reason`);
  }
  if (linked.has(r.pattern) && listed) findings.push(`route ${r.pattern}: a page links to it now; remove it from NOT_LINKED`);
  if (listed?.url && !reached.has(r.pattern)) findings.push(`route ${r.pattern}: NOT_LINKED's ${listed.url} does not reach it`);
}
for (const n of NOT_LINKED) {
  if (!routes.some((r) => r.pattern === n.pattern)) findings.push(`NOT_LINKED lists ${n.pattern}, which is not in the route table`);
}

// --- the browser --------------------------------------------------------------------------------

async function checkPage(ctx, where, url) {
  const page = await ctx.newPage();
  const found = [];
  let open = true;
  const add = (check, msg) => open && found.push(`${where} ${url.pathname}${url.search}: [${check}] ${msg}`);
  page.on('console', (m) => m.type() === 'error' && add(2, `console error: ${m.text()}`));
  page.on('pageerror', (e) => add(2, `uncaught error: ${e.message}`));
  page.on('requestfailed', (r) => new URL(r.url()).origin === url.origin && add(2, `request failed: ${r.url()} (${r.failure()?.errorText})`));
  page.on('response', (r) => new URL(r.url()).origin === url.origin && r.status() >= 400 && add(2, `${r.request().method()} ${r.url()} answered ${r.status()}`));
  await page.exposeFunction('__uiCheckCSP', (msg) => add(2, `CSP violation: ${msg}`));
  await page.addInitScript(() => {
    document.addEventListener('securitypolicyviolation', (e) => window.__uiCheckCSP(`${e.violatedDirective} blocked ${e.blockedURI || 'an inline resource'}`));
  });

  await page.goto(url.href, { waitUntil: 'load' });
  await page.waitForLoadState('networkidle', { timeout: 3000 }).catch(() => {});
  await page.evaluate(() => document.fonts.ready);

  const overflow = await page.evaluate(() => {
    const de = document.documentElement;
    if (de.scrollWidth <= de.clientWidth) return null;
    const culprits = [];
    for (const el of document.body.querySelectorAll('*')) {
      if (el.getBoundingClientRect().right <= de.clientWidth + 0.5) continue;
      let p = el.parentElement;
      while (p && p !== document.body && getComputedStyle(p).overflowX === 'visible') p = p.parentElement;
      if (p && p !== document.body) continue; // inside its own scroll or clip container
      culprits.push(el.tagName.toLowerCase() + (el.id ? '#' + el.id : '') + [...el.classList].map((c) => '.' + c).join(''));
      if (culprits.length === 3) break;
    }
    return `scrollWidth ${de.scrollWidth} > clientWidth ${de.clientWidth}; widest: ${culprits.join(', ') || 'unknown'}`;
  });
  if (overflow) add(1, `page scrolls sideways: ${overflow}`);

  const axe = await new AxeBuilder({ page }).withTags(AXE_TAGS).disableRules(DISABLED_RULES.map((r) => r.id)).analyze();
  for (const v of axe.violations) {
    add(3, `axe ${v.id}: ${v.help} (${v.nodes.length}×, first: ${v.nodes[0]?.target.join(' ')})`);
  }
  open = false;
  await page.close();
  return found;
}

// The weight of a page (docs/UI.md, "Budget"): the bytes transferred to load it with an empty cache,
// headers and compressed bodies of every same-origin response until the network is idle (the HTML,
// CSS, JS, fonts, the icon sprite, htmx fragments), images not counted. Above BUDGET_KB is a finding.
const BUDGET_KB = 60;

async function weighPage(url) {
  const ctx = await browser.newContext({ viewport: { width: 390, height: HEIGHT } }); // a new context: an empty cache
  const page = await ctx.newPage();
  const sized = [];
  page.on('requestfinished', (req) => {
    if (new URL(req.url()).origin !== url.origin || ['image', 'media'].includes(req.resourceType())) return;
    sized.push(req.sizes().then((s) => s.responseHeadersSize + s.responseBodySize));
  });
  await page.goto(url.href, { waitUntil: 'load' });
  await page.waitForLoadState('networkidle', { timeout: 3000 }).catch(() => {});
  const bytes = (await Promise.all(sized)).reduce((a, b) => a + b, 0);
  await ctx.close();
  return bytes;
}

const browser = await launch().catch((e) => stop(e.message));
const pageList = [...pages.values()];
for (const [k, u] of pages) console.log(`page ${u.pathname}${u.search}  (${k})`);
if (loginOrigin) {
  for (const p of ['/login', '/login/reset']) {
    const u = new URL(p, loginOrigin);
    pageList.push(u);
    console.log(`page ${u.pathname}  (${loginOrigin})`);
  }
}
let heaviest = 0;
try {
  for (const u of pageList) {
    const kb = (await weighPage(u)) / 1024;
    heaviest = Math.max(heaviest, kb);
    console.log(`weight ${u.pathname}${u.search}: ${kb.toFixed(1)} KB`);
    if (kb > BUDGET_KB) findings.push(`weight ${u.pathname}${u.search}: ${kb.toFixed(1)} KB transferred with an empty cache, over the budget of ${BUDGET_KB} KB`);
  }
} catch (e) {
  stop(`a page could not be weighed: ${e.message.split('\n')[0]}`);
}
const combos = THEMES.flatMap((theme) => WIDTHS.map((width) => ({ theme, width })));
try {
  const results = await Promise.all(combos.map(async ({ theme, width }) => {
    const ctx = await browser.newContext({ viewport: { width, height: HEIGHT }, colorScheme: theme });
    const out = [];
    for (const url of pageList) out.push(...await checkPage(ctx, `${theme} ${width}px`, url));
    await ctx.close();
    return out;
  }));
  findings.push(...results.flat());
} catch (e) {
  // The instance died or the browser crashed mid-run: that is no finding, the check could not run.
  stop(`a page check could not run: ${e.message.split('\n')[0]}`);
} finally {
  await browser.close();
}

for (const f of findings) console.log(f);
console.log(`ui-check: ${pageList.length} pages × ${THEMES.length} themes × ${WIDTHS.length} widths = ${pageList.length * combos.length} views checked, heaviest page ${heaviest.toFixed(1)} KB of ${BUDGET_KB} KB, ${findings.length} findings`);
process.exit(findings.length ? 1 : 0);
