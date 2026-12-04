// Line diff for the review pane. Bodies are capped at 2000 characters, so a
// bounded LCS table keeps both the unified and paired views deterministic.
export function reviewDiff(accepted, proposed) {
  const before = accepted ? accepted.split('\n') : [];
  const after = proposed ? proposed.split('\n') : [];
  const table = Array.from({ length: before.length + 1 }, () => new Uint16Array(after.length + 1));
  for (let i = before.length - 1; i >= 0; i--) {
    for (let j = after.length - 1; j >= 0; j--) {
      table[i][j] = before[i] === after[j] ? table[i + 1][j + 1] + 1 : Math.max(table[i + 1][j], table[i][j + 1]);
    }
  }
  const lines = [];
  let i = 0, j = 0;
  while (i < before.length || j < after.length) {
    if (i < before.length && j < after.length && before[i] === after[j]) {
      lines.push({ kind: 'same', before: before[i], after: after[j], old: i + 1, now: j + 1 }); i++; j++;
    } else if (j < after.length && (i === before.length || table[i][j + 1] > table[i + 1][j])) {
      lines.push({ kind: 'add', after: after[j], now: j + 1 }); j++;
    } else {
      lines.push({ kind: 'remove', before: before[i], old: i + 1 }); i++;
    }
  }
  return lines;
}

export function splitReviewDiff(lines) {
  const rows = [];
  let removed = [], added = [];
  const flush = () => {
    for (let i = 0; i < Math.max(removed.length, added.length); i++) rows.push({ before: removed[i] || null, after: added[i] || null });
    removed = []; added = [];
  };
  for (const line of lines) {
    if (line.kind === 'same') { flush(); rows.push({ before: line, after: line }); }
    else if (line.kind === 'remove') removed.push(line);
    else added.push(line);
  }
  flush();
  return rows;
}
