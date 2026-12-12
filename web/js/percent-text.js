// The one usage or quota percent formatter. A whole value has no decimal; any other value has one, rounded to the tenth first (42.04 is 42%).
// A value under 100 never shows 100% (99.96 is 99.9%); 100 and above show as they are. Not a finite number (Number.isFinite) is '-'. Pure, no imports.
export const percentText = value => Number.isFinite(value) ? `${value < 100 ? Math.min(Math.round(value * 10) / 10, 99.9) : Math.round(value * 10) / 10}%` : '-';
