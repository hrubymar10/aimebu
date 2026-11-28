const { settings } = require('./_shared.js');
module.exports = { async run({ page }) { await settings(page, 'telemetry', 'telemetry', '#telemetry-enabled', '#telemetry-facts'); } };
