// The New project dialog's form. The `<dialog id="project-dialog">` stays a
// static element of index.html that Preact fills, like the other static
// dialogs (Machines, the Claude Code import); the adapter keeps the dialog
// element, its open state and the sidebar's New project button, and hands the
// submit and close through. The workspace folder field stays the shared
// attachFolderField island, attached to the rendered input once (the
// onboarding's project step does the same, web/js/pages/onboarding/components.js:8).
import { html, render, signal, useLayoutEffect, useRef } from '../../ui.js';
import { attachFolderField } from '../../folder-field.js';

const NewProjectForm = ({ error, offer, onHome, onSubmit, onCreateFolder, onClose }) => {
  const form = useRef(null);
  useLayoutEffect(() => { attachFolderField(form.current.elements.folder, onHome); }, []);
  const send = event => { event.preventDefault(); onSubmit(event.currentTarget); };
  return html`<form id="project-form" novalidate ref=${form} onSubmit=${send}>
    <header><h2>New project</h2><button id="project-cancel" class="btn-icon" type="button" aria-label="Close new project dialog" title="Close new project dialog" onClick=${onClose}><span class="icon-mask icon-mask-close" aria-hidden="true"></span></button></header>
    <label>Project name<input name="name" placeholder="e.g. billing-service" required /></label>
    <label>Folder path<input name="folder" placeholder="/path/to/the/repo" required onInput=${() => { offer.value = false; }} /></label>
    <p id="project-error" class="error" role="alert">${error.value}${offer.value && html`<button id="project-create-folder" type="button" class="btn btn-sm" onClick=${() => onCreateFolder(form.current)}>Create folder</button>`}</p>
    <footer><button id="project-cancel-footer" type="button" class="btn" onClick=${onClose}>Cancel</button><button type="submit" class="btn btn-primary">Create</button></footer>
  </form>`;
};

export function mountNewProject(dialog, { onHome, onCreate }) {
  const error = signal('');
  // A folder_missing answer leaves the offer up beside its message; typing in the folder field takes it back.
  const offer = signal(false);
  render(html`<${NewProjectForm} error=${error} offer=${offer} onHome=${onHome} onSubmit=${form => onCreate(form)} onCreateFolder=${form => onCreate(form, true)} onClose=${() => dialog.close()} />`, dialog);
  const form = dialog.querySelector('#project-form');
  return {
    // The error line is the form's; a fresh opening starts without one. An offer goes with the folder_missing message only.
    say(text, withOffer = false) { error.value = text; offer.value = !!withOffer; },
    open() { error.value = ''; offer.value = false; dialog.showModal(); form.elements.name.focus(); },
    close() { dialog.close(); },
    reset() { form.reset(); offer.value = false; },
  };
}
