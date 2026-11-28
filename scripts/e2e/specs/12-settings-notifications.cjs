const { settings } = require('./_shared.js');
module.exports = { async run({ page }) { await settings(page, 'notifications', 'notifications', '#notification-muted', '#notification-volume'); } };
