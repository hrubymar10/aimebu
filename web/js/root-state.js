// The one root-state write. The page's theme, input modality and debug inspector are attributes of the document element (the CSS keys on
// html[data-theme], html[data-input], html[data-debug-inspector]); every caller names its attribute here instead of writing the dataset itself.

// `name` is the state's name in camel case ("debugInspector"); it becomes the attribute ("data-debug-inspector"). `null` or `undefined` removes
// the attribute (the state falls back to its default); anything else is set as its value.
export function setRootState(name, value) {
  const attribute = `data-${name.replace(/[A-Z]/g, letter => `-${letter.toLowerCase()}`)}`;
  if (value === null || value === undefined) document.documentElement.removeAttribute(attribute);
  else document.documentElement.setAttribute(attribute, value);
}
