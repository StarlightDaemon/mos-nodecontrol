// A small MOS host double for the page tests: it compiles the real Vue
// single-file components (following their imports), renders them into plain
// objects, and stands in for Vuetify's components. No browser, no network.
import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import { createRenderer, h, nextTick } from 'vue';
import { compileScript, parse } from 'vue/compiler-sfc';
import { queryLimiter } from '../src/metrics.js';

// The page tests settle without real time passing, so they lift the page's
// limit of queries per second; tests/ratelimit.mjs puts it back and checks
// it on a whole first load against a clock of its own.
queryLimiter.perSecond = Infinity;

const cache = new Map();
// load compiles src/<file> and every .vue file it imports.
export async function load(file) {
  const url = new URL('../src/' + file, import.meta.url);
  if (cache.has(url.href)) return cache.get(url.href);
  const { descriptor, errors } = parse(await readFile(url, 'utf8'));
  assert.deepEqual(errors, [], file);
  let code = compileScript(descriptor, { id: file, inlineTemplate: true }).content;
  const imports = [...code.matchAll(/from\s+['"](\.\/[^'"]+)['"]/g)].map(m => m[1]);
  for (const spec of new Set(imports)) {
    const target = spec.endsWith('.vue') ? (await load(spec.slice(2))).href : new URL('../src/' + spec.slice(2), import.meta.url).href;
    code = code.replaceAll(`'${spec}'`, JSON.stringify(target)).replaceAll(`"${spec}"`, JSON.stringify(target));
  }
  code = code.replace(/from ['"]vue['"]/g, 'from ' + JSON.stringify(import.meta.resolve('vue')));
  const href = 'data:text/javascript;base64,' + Buffer.from(code).toString('base64');
  const loaded = { href, component: (await import(href)).default };
  cache.set(url.href, loaded);
  return loaded;
}

export function element(type, text = '') {
  return { type, text, children: [], parent: null, addEventListener() {}, options: [], getRootNode: () => ({ activeElement: null }) };
}
function remove(child) {
  if (child.parent) child.parent.children.splice(child.parent.children.indexOf(child), 1);
  child.parent = null;
}
export const renderer = createRenderer({
  createElement: element, createText: text => element('#text', text),
  createComment: () => element('#comment'), patchProp(node, key, _previous, value) { node[key] = value; },
  parentNode: node => node.parent,
  nextSibling: node => node.parent?.children[node.parent.children.indexOf(node) + 1],
  setText: (node, text) => { node.text = text; },
  setElementText: (node, text) => { node.text = text; node.children = []; },
  remove,
  insert(node, parent, anchor) {
    remove(node);
    node.parent = parent;
    if (anchor) parent.children.splice(parent.children.indexOf(anchor), 0, node);
    else parent.children.push(node);
  },
});
export const text = node => [node.text, ...node.children.map(text)].join(' ').replace(/\s+/g, ' ');
export function clicks(node, label, found = []) {
  if (node.onClick && text(node).trim() === label) found.push(node.onClick);
  node.children.forEach(child => clicks(child, label, found));
  return found;
}
export const click = (root, label, index = 0) => {
  const handlers = clicks(root, label);
  assert.ok(handlers[index], 'no button ' + label);
  return handlers[index]();
};
export function find(node, test) { return test(node) ? node : node.children.map(child => find(child, test)).find(Boolean); }
export function findAll(node, test, found = []) {
  if (test(node)) found.push(node);
  node.children.forEach(child => findAll(child, test, found));
  return found;
}
export const VUETIFY = ['VCard', 'VCardTitle', 'VCardText', 'VChip', 'VSpacer', 'VBtn', 'VIcon', 'VAlert', 'VTable'];

// mount renders a component with the stand-in Vuetify components and the
// translations the host would provide.
export function mount(component, { props = {}, messages = {} } = {}) {
  const app = renderer.createApp(component, props);
  app.config.globalProperties.$t = (key, params = {}) => {
    const id = key.split('.')[1];
    assert.ok(Object.hasOwn(messages, id), 'missing translation ' + key);
    return messages[id].replace(/\{(\w+)\}/g, (_, field) => params[field]);
  };
  for (const name of VUETIFY) app.component(name, { setup: (_, { slots }) => () => h('div', slots.default?.()) });
  const root = element('root');
  app.mount(root);
  return { app, root };
}
export const settle = async (turns = 6) => { for (let i = 0; i < turns; i++) { await new Promise(resolve => setImmediate(resolve)); await nextTick(); } };

// A fake clock for polling tests: timers run only when the test says so.
export function fakeTimers() {
  const timers = [];
  return {
    timers,
    setTimer: (fn, ms) => { timers.push({ fn, ms, live: true }); return timers.length; },
    clearTimer: id => { if (timers[id - 1]) timers[id - 1].live = false; },
    pending: () => timers.filter(t => t.live),
    // run fires the oldest live timer and reports its delay.
    async run() {
      const next = timers.find(t => t.live);
      assert.ok(next, 'no timer is waiting');
      next.live = false;
      await next.fn();
      return next.ms;
    },
  };
}
