// The shell's standing status pieces: the startup card, the toast and the
// connection dot. app.js drives them through the small API mount returns; the
// pieces themselves are Preact, so the shell's boot keeps no hand-built DOM.
// The hosts are static `display:contents` spans of index.html (one in the
// topbar's nav for the dot, one at the end of #app-view for the other two),
// so the pieces keep their ids, classes and fixed positions and the CSS and
// the page tests read them unchanged.
import { html, render, signal } from '../../ui.js';
import { EntityText } from '../../components/entity-text.js';

const StartupStatus = ({ state }) => {
  const value = state.value, busy = value === 'loading';
  return html`<div id="startup-status" role="status" hidden=${value === 'ready'} data-loading=${String(busy)}>
    <span>${busy ? 'Finishing sign-in…' : value === 'timeout' ? "Some checks didn't finish." : ''}</span>
    <button type="button" class="btn btn-primary" hidden=${value !== 'timeout'} onClick=${() => location.reload()}>Retry</button>
  </div>`;
};

const AppToast = ({ toast, context }) => html`<p id="app-toast" role="status" hidden=${!toast.value}><${EntityText} text=${toast.value} context=${context.value} /></p>`;

const ConnectionDot = ({ label }) => html`<span
  id="connection"
  class=${`status-indicator ${label.value === 'Connected' ? 'connected' : 'disconnected'}`}
  role="status"
  title=${label.value}
  aria-label=${label.value}
><span class="status-dot"></span></span>`;

export function mountShellStatus(statusHost, connectionHost) {
  const startupState = signal('ready');
  const toast = signal('');
  const toastContext = signal(null);
  const connection = signal('Disconnected');
  let toastTimer;
  render(html`<${StartupStatus} state=${startupState} /><${AppToast} toast=${toast} context=${toastContext} />`, statusHost);
  render(html`<${ConnectionDot} label=${connection} />`, connectionHost);
  return {
    // 'loading' shows the spinner card, 'timeout' shows it with Retry, 'ready' hides it.
    startup(state) { startupState.value = state; },
    // The toast shows a message for five seconds; a newer message replaces it and restarts the timer.
    toast(message, context) {
      clearTimeout(toastTimer);
      toastContext.value = context || null;
      toast.value = message;
      if (message) toastTimer = setTimeout(() => { toast.value = ''; }, 5000);
    },
    // 'Connected' or 'Disconnected', as the event stream reports its state.
    connection(label) { connection.value = label; },
  };
}
