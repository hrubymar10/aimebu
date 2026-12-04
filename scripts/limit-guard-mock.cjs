// A status-only stand-in for the account-limit hold API in browser tests.
'use strict';
class LimitGuardMock {
  constructor() {
    this.calls = 0;
    this.forbidden = false;
    this.tools = {
      claude: { result: { state: 'limit', profile: 'local', percent: 96, window: 'weekly', limit: 95 }, held: true, since: new Date(Date.now() - 600000).toISOString() },
      codex: { result: { state: 'ok', profile: 'main', percent: 40, window: 'session', limit: 98 }, held: false, since: null },
    };
  }
  handle(method, pathname) {
    if (method !== 'GET' || pathname !== '/api/limit-guard') return { status: 404, body: { message: 'not found' } };
    this.calls++;
    if (this.forbidden) return { status: 403, body: { message: 'owner only' } };
    return { status: 200, body: { tools: structuredClone(this.tools) } };
  }
}
module.exports = { LimitGuardMock };
