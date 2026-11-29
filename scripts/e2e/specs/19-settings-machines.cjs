const { settings } = require('./_shared.js');

// v2.0 refuses remote machines unless the server's environment force-enables them, and the e2e server does not: the machines list shows, and
// the Pair button stays hidden (the pairing flows run against a force-enabled server in scripts/test-ui.cjs).
module.exports = { async run({ page }) {
  await settings(page, 'machines', 'machines', '#machines-list');
  await page.locator('#machine-add').waitFor({ state: 'hidden', timeout: 20000 });
} };
