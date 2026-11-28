const { settings } = require('./_shared.js');
module.exports = { async run({ page }) { await settings(page, 'users', 'users', '#users-project', '#users-invite-role'); } };
