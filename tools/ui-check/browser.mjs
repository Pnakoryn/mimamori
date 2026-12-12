// SPDX-License-Identifier: GPL-3.0-or-later
// Finds a browser for Playwright: used by check.mjs and by one-off scripts (docs/UI.md, "One-off
// browser checks").
import { accessSync, constants } from 'node:fs';
import path from 'node:path';
import { chromium } from 'playwright';

function which(name) {
  for (const dir of (process.env.PATH || '').split(path.delimiter)) {
    const p = path.join(dir, name);
    try {
      accessSync(p, constants.X_OK);
      return p;
    } catch { /* next */ }
  }
  return null;
}

// Playwright's own Chromium if it has one, else the system's; UI_CHECK_BROWSER names one. Never downloads.
// Throws an Error when there is none.
export async function launch() {
  const noBrowser = 'no browser for Playwright: install Chromium, or run `npx playwright install chromium` in tools/ui-check.';
  if (process.env.UI_CHECK_BROWSER) return chromium.launch({ executablePath: process.env.UI_CHECK_BROWSER });
  try {
    return await chromium.launch();
  } catch (e) {
    if (!/Executable doesn't exist/.test(e.message)) throw e;
  }
  for (const name of ['chromium', 'chromium-browser', 'google-chrome-stable', 'google-chrome']) {
    const exe = which(name);
    if (exe) return chromium.launch({ executablePath: exe });
  }
  throw new Error(noBrowser);
}
