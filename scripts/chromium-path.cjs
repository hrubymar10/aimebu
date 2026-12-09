const fs = require('node:fs');

function chromiumPath() {
  const override = process.env.CHROMIUM_PATH;
  const candidates = override ? [override] : process.platform === 'darwin'
    ? ['/Applications/Chromium.app/Contents/MacOS/Chromium', '/Applications/Google Chrome.app/Contents/MacOS/Google Chrome']
    : ['/usr/bin/chromium', '/usr/bin/chromium-browser', '/usr/bin/google-chrome'];
  for (const candidate of candidates) {
    try { fs.accessSync(candidate, fs.constants.X_OK); return candidate; } catch {}
  }
  throw new Error(`Chromium executable not found; set CHROMIUM_PATH to an executable browser path${override ? ` (tried ${override})` : ''}`);
}

// A desktop browser has a mouse: `(hover: hover)` and `(pointer: fine)` match, and the app puts its hover rules behind `@media (hover: hover)`.
// Headless Chromium on Linux has no pointing device and reports `(hover: none)`, so a test that hovers saw none of them. On Linux this
// module therefore wraps `puppeteer.launch`: the browser starts with a mouse (`--blink-settings`), and puppeteer's `setViewport` is kept
// from sending `Emulation.setTouchEmulationEnabled {enabled: false}`, the call that takes the mouse away again. Touch emulation switched
// ON (`hasTouch`) is not touched, so the touch tests still see `(hover: none) and (pointer: coarse)`. macOS has a real pointer and is left alone.
const mouseArgs = ['--blink-settings=primaryHoverType=2,availableHoverTypes=2,primaryPointerType=4,availablePointerTypes=4'];
function giveLinuxHeadlessAMouse() {
  if (process.platform !== 'linux') return;
  let puppeteer;
  try { puppeteer = require('puppeteer-core'); } catch { try { puppeteer = require('/usr/local/lib/node_modules/puppeteer-core'); } catch { return; } }
  const { ChromeLauncher, CdpCDPSession } = puppeteer;
  if (!ChromeLauncher || !CdpCDPSession || CdpCDPSession.prototype.__mouse) return;
  CdpCDPSession.prototype.__mouse = true;
  const send = CdpCDPSession.prototype.send;
  CdpCDPSession.prototype.send = function (method, params, ...rest) {
    if (method === 'Emulation.setTouchEmulationEnabled' && params && params.enabled === false) return Promise.resolve();
    return send.call(this, method, params, ...rest);
  };
  const compute = ChromeLauncher.prototype.computeLaunchArguments;
  ChromeLauncher.prototype.computeLaunchArguments = async function (...args) {
    const result = await compute.apply(this, args);
    result.args = [...result.args, ...mouseArgs];
    return result;
  };
}
module.exports = { chromiumPath, giveLinuxHeadlessAMouse };
