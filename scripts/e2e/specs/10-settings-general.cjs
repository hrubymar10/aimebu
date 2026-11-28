const { settings } = require('./_shared.js');
module.exports = { async run({ page }) { await settings(page, 'appearance', 'general', '#theme-select', '#sidebar-preview'); } };
