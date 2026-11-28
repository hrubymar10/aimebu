const { settings } = require('./_shared.js');
module.exports = { async run({ page }) { await settings(page, 'usages', 'usages', '#usages-list', '#usages-switcher'); } };
