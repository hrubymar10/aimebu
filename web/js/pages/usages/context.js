import { signal } from '../../ui.js';

// The project of the room the person has open, set by the app shell when a room opens: the switch-affected card sorts that
// project first when it lists the affected agents grouped by project. One module-level signal, so the Settings dialog and the
// side panel read the same value without the app threading a project context through both.
export const currentProjectID = signal('');
