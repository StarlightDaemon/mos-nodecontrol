// A Vite plugin that adds manifest.json to the built page.
//
// MOS lists installed plugins from /var/www/mos-plugins/<name>/manifest.json
// (docs/mos-platform-notes.md). The file is made from plugin.config.js, so
// the page, the package and MOS all read the same values.
//
// Written from Rollup's plugin documentation: the `generateBundle` hook and
// `this.emitFile` with an asset of a fixed file name.

// Every key the manifest may have, in the order it is written.
// "always": written even when plugin.config.js has no value (as '').
const FIELDS = [
  ['name', 'always'],
  ['displayName', 'always'],
  ['description', 'always'],
  ['version', 'always'],
  ['icon', 'always'],
  ['author', 'always'],
  ['homepage', 'always'],
  ['category', 'if set'],
  ['architecture', 'if set'],
  ['repository', 'if set'],
  ['support', 'if set'],
  ['commands', 'if set'],
];

export function manifestOf(config, version) {
  const values = { ...config, version, displayName: config.displayName || config.name };
  const manifest = {};
  for (const [key, when] of FIELDS) {
    if (values[key]) manifest[key] = values[key];
    else if (when === 'always') manifest[key] = '';
  }
  // MOS shows a card on its own Dashboard for a plugin whose manifest says
  // `widget: true`; it loads the exposed module ./Widget for it.
  if (config.widget === true) manifest.widget = true;
  return manifest;
}

export default function pluginManifest(config, version) {
  return {
    name: 'mos-nodecontrol:manifest',
    generateBundle() {
      this.emitFile({
        type: 'asset',
        fileName: 'manifest.json',
        source: JSON.stringify(manifestOf(config, version), null, 2),
      });
    },
  };
}
