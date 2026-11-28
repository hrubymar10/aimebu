const { settings } = require('./_shared.js');
module.exports = { async run({ page }) { await settings(page, 'roles', 'roles', '#role-new', '#roles-cards'); } };
