import { mountPreactPage } from '../mount-page.js';
import { mountHost } from '../mount-host.js';
import { PoolGapsStore } from './store.js';
import { PoolGapsPage } from './components.js';

// The empty-pool popup adapter: a body-level Preact root that draws nothing while it is closed. `mayEdit(projectID)` says whether the
// person may edit that project's pools (the instance owner, an admin, or the project's owner or operator); a viewer sees a notice.
export class PoolGaps {
  constructor({ mayEdit, blocked, host = mountHost({ tag: 'div', id: 'pool-gaps-host' }) }) {
    this.hostHandle = host;
    this.store = new PoolGapsStore({ mayEdit, blocked });
    this.page = mountPreactPage(host.node, () => PoolGapsPage({ store: this.store }), { onError: error => console.error('pool-gaps:', error) });
  }

  // The login-time check and the pool_gap_detected event both land here.
  check() { return this.store.check(); }

  yield() { this.store.yield(); }

  destroy() { this.page.destroy(); this.hostHandle.destroy(); }
}
