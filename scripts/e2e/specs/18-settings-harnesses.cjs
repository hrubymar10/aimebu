const { settings } = require('./_shared.js');
module.exports = { async run({ page }) { await settings(page, 'harnesses', 'harnesses', '#harnesses-list', '#harness-add'); } };
