const { settings } = require('./_shared.js');
module.exports = { async run({ page }) { await settings(page, 'machines', 'machines', '#machines-list', '#machine-add'); } };
