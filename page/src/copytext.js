// The page as plain text: what a part of the page shows, written out so it
// can be pasted into a message instead of a screenshot. Used by the Copy
// report button and when a selection inside the plugin is copied.
//
// It reads the rendered page and nothing else: no stored value, no query, no
// MOS session. What is not on the screen is not in the text: hidden
// sections, closed "details" and password fields are left out. Buttons are
// written as [Label], with their state where they have one; a drawing
// (role="img") is written as its label.

const INLINE = new Set(['span', 'strong', 'b', 'em', 'i', 'small', 'code', 'a', 'label', 'abbr', 'sub', 'sup', 'u', 'mark', 'kbd']);
const SKIP = new Set(['script', 'style', 'template', 'svg', 'noscript', 'textarea', 'datalist']);

const isText = node => node.nodeType === 3 || node.type === '#text';
const isElement = node => node.nodeType === 1 || (node.nodeType === undefined && typeof node.type === 'string' && !node.type.startsWith('#'));
const tagOf = node => String(node.tagName || node.type || '').toLowerCase();
// Children, text included. (The test renderer keeps an element's only text
// on the element itself; a browser always has a text node.)
const kids = node => {
  const list = Array.from(node.childNodes || node.children || []);
  return node.nodeType === undefined && typeof node.text === 'string' && node.text && node.type !== '#text' ? [{ type: '#text', text: node.text, parent: node, of: node }, ...list] : list;
};
// An attribute, from a real element or from the test renderer's plain object.
const attr = (node, name) => {
  if (typeof node.getAttribute === 'function') return node.getAttribute(name);
  const value = node[name];
  return value === undefined || value === false ? null : value === true ? '' : value;
};
const flag = (node, name) => { const value = attr(node, name); return value !== null && value !== 'false'; };
const classes = node => String(attr(node, 'class') || '').split(/\s+/);
const textValue = node => node.nodeValue ?? node.data ?? node.text ?? '';
const tidy = text => text.replace(/[ \t\u00a0]+/g, ' ').replace(/\( /g, '(').replace(/ ([),.;:])(?= |$)/g, '$1').trim();

const isButton = (node, tag) => tag === 'button' || ['button', 'tab'].includes(attr(node, 'role')) || classes(node).includes('v-btn');

// textOf writes out `root`. `part`, when given, limits it to a selection:
// part.has(node) says whether a node is in it at all, part.cut(node, text)
// trims a text node the selection only partly covers.
export function textOf(root, part = null) {
  const out = [];
  const push = text => out.push(text);
  const line = () => out.push('\n');
  const inner = node => { const from = out.length; kids(node).forEach(child => walk(child)); return tidy(out.splice(from).join('').replace(/\n+/g, ' ')); };

  function walk(node, context = {}) {
    if (part && !part.has(node.of || node)) return;
    if (isText(node)) { push(part ? part.cut(node, textValue(node)) : textValue(node)); return; }
    if (!isElement(node)) return;
    const tag = tagOf(node);
    if (SKIP.has(tag) || classes(node).includes('v-icon') || flag(node, 'hidden') || attr(node, 'aria-hidden') === 'true' || attr(node, 'aria-hidden') === '' || flag(node, 'data-nc-nocopy')) return;
    if (flag(node, 'data-nc-private')) { push('[hidden]'); return; }
    // A card's small line drawing says nothing in words; its value is next to it.
    if (context.card && (attr(node, 'role') === 'img' || classes(node).some(name => name === 'nc-spark' || name === 'nc-bar'))) return;
    if (context.fact && tag === 'small') { kids(node).forEach(child => walk(child, context)); push(': '); return; }
    if (attr(node, 'role') === 'img') {
      // A drawing: its label, then whatever text is drawn with it (axis values, an open tooltip).
      const label = attr(node, 'aria-label');
      line(); if (label) push(`(${label}) `);
      kids(node).forEach(child => walk(child, context));
      line();
      return;
    }
    if (tag === 'br') { line(); return; }
    if (tag === 'input') {
      const type = String(attr(node, 'type') || 'text').toLowerCase();
      if (type === 'password' || type === 'hidden' || type === 'file') return;
      if (type === 'checkbox' || type === 'radio') push(node.checked ? ' [x] ' : ' [ ] ');
      else push(` ${node.value === undefined || node.value === null || node.value === '' ? '(empty)' : node.value} `);
      return;
    }
    if (tag === 'select') {
      const chosen = node.selectedOptions?.[0] || kids(node).find(option => isElement(option) && (option.selected === true || (node.value !== undefined && String(attr(option, 'value') ?? inner(option)) === String(node.value))));
      push(` ${chosen ? tidy(chosen.textContent ?? inner(chosen)) : '(nothing chosen)'} `);
      return;
    }
    if (isButton(node, tag)) {
      const named = tidy(String(attr(node, 'aria-label') || ''));
      // A whole card that is one big button (the Cluster view's server cards):
      // its name as the action, then its content written out like any other.
      if (named && kids(node).filter(isElement).length > 2) {
        // Each row of the card is laid out as a block by its style sheet, so
        // each gets its own line; a row of small facts gets one line per fact.
        line(); push(`[${named}]`); line();
        const row = (child, fact) => { line(); walk(child, { ...context, card: true, fact }); line(); };
        for (const child of kids(node)) {
          if (isElement(child) && classes(child).includes('nc-facts')) kids(child).forEach(fact => row(fact, true));
          else row(child, false);
        }
        return;
      }
      const label = inner(node) || named;
      if (!label) return;
      const state = flag(node, 'disabled') || attr(node, 'aria-disabled') === 'true' ? ': not available'
        : attr(node, 'aria-pressed') === 'true' || attr(node, 'aria-pressed') === '' || attr(node, 'aria-selected') === 'true' || attr(node, 'aria-selected') === '' ? ': selected' : '';
      push(` [${label}${state}] `);
      return;
    }
    if (tag === 'details') {
      const open = node.open === true || flag(node, 'open');
      for (const child of kids(node)) if (open || (isElement(child) && tagOf(child) === 'summary')) walk(child, context);
      line();
      return;
    }
    if (tag === 'table') {
      // A table whose cells carry their column's name is written as
      // "name: value" pairs, so its header row is not repeated.
      const labelled = kids(node).some(function has(child) { return isElement(child) && (attr(child, 'data-label') !== null || kids(child).some(has)); });
      line(); kids(node).forEach(child => walk(child, { labelled })); line();
      return;
    }
    if (tag === 'thead' && context.labelled) return;
    if (tag === 'tr') {
      const cells = kids(node).filter(isElement).map(cell => {
        const from = out.length; walk(cell, context);
        const value = tidy(out.splice(from).join('').replace(/\n+/g, ' '));
        const label = attr(cell, 'data-label');
        return label ? `${label}: ${value || '—'}` : value;
      }).filter(Boolean);
      line(); push(cells.join(' · ')); line();
      return;
    }
    if (tag === 'li') { line(); push('- '); kids(node).forEach(child => walk(child, context)); line(); return; }
    if (tag === 'dt') { line(); kids(node).forEach(child => walk(child, context)); push(': '); return; }
    if (tag === 'dd') { kids(node).forEach(child => walk(child, context)); line(); return; }
    if (tag === 'td' || tag === 'th') { kids(node).forEach(child => walk(child, context)); return; }
    // Inline pieces are often laid out side by side with no space in the
    // markup ("<span>CPU</span><b>38 %</b>"): keep them apart.
    if (INLINE.has(tag)) { push(' '); kids(node).forEach(child => walk(child, context)); push(' '); return; }
    const heading = /^h[1-6]$/.test(tag) || classes(node).includes('v-card-title');
    line(); if (heading) push('\f');
    kids(node).forEach(child => walk(child, context));
    line();
  }
  walk(root);
  // One line per block, no empty lines, except one before each heading.
  const lines = out.join('').split('\n').map(tidy).filter(text => text.replace(/\f/g, ''));
  return lines.map((text, i) => (i && text.includes('\f') ? '\n' : '') + tidy(text.replace(/\f/g, ''))).join('\n').trim();
}

// A key fingerprint is written the way the page's tables show it, never whole.
export const shortenKeys = text => text.replace(/\b([0-9a-f]{8})[0-9a-f]{52}([0-9a-f]{4})\b/g, '$1…$2');

// reportText is the Copy report text for the view now on the screen.
export function reportText(root, { view, server, plugin, mos, time = new Date() } = {}) {
  const head = ['MOS NodeControl report', `View: ${view || '—'}`, `Server: ${server || '—'}`,
    `MOS NodeControl ${plugin || '—'} · MOS ${mos || '—'}`, `Time: ${time.toISOString()}`, '----'];
  return shortenKeys(head.join('\n') + '\n' + textOf(root)) + '\n';
}

// selectionPart turns the browser's selection into the `part` textOf takes,
// or null when the selection is not one range inside `root`.
export function selectionPart(root, selection) {
  if (!selection || selection.isCollapsed || selection.rangeCount !== 1) return null;
  const range = selection.getRangeAt(0);
  if (!root.contains(range.commonAncestorContainer)) return null;
  return {
    has: node => node === root || node.contains?.(range.startContainer) || selection.containsNode(node, true),
    cut: (node, text) => text.slice(node === range.startContainer ? range.startOffset : 0, node === range.endContainer ? range.endOffset : undefined),
  };
}
