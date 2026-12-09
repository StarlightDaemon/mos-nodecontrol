// Build settings for the page. Written from the documentation that ships
// with the two build tools in node_modules (Vite's configuration types and
// the README of @originjs/vite-plugin-federation), and from what MOS needs
// from a plugin page (docs/mos-platform-notes.md). Each setting says why it
// is here.
import { defineConfig } from 'vite';
import vue from '@vitejs/plugin-vue';
import federation from '@originjs/vite-plugin-federation';
import plugin from './plugin.config.js';
import pluginManifest from './build/manifest.js';

// `make` passes the version from the VERSION file; a bare `npm run build`
// falls back to the one in plugin.config.js (`make check-version` keeps the
// two equal).
const version = process.env.PLUGIN_VERSION || plugin.version;

// MOS serves a plugin's page from a folder with the plugin's name.
const folder = `dist/${plugin.name}`;

// The page is not an application of its own. MOS's frontend loads it at run
// time as a federated "remote": it fetches remoteEntry.js, asks it for a
// module by name, and gives it its own copy of Vue.
const remote = federation({
  name: plugin.name,
  filename: 'remoteEntry.js',
  exposes: {
    './Plugin': './src/Plugin.vue', // the page
    './Widget': './src/Widget.vue', // the card on the MOS Dashboard
    './Locales': './src/locales/index.js', // the page's texts
  },
  shared: ['vue'],
});

export default defineConfig(() => {
  const config = {
    plugins: [vue(), remote, pluginManifest(plugin, version)],
    // Constants the source reads (the version shown on the page).
    define: {
      __PLUGIN_VERSION__: JSON.stringify(version),
      __PLUGIN_NAME__: JSON.stringify(plugin.displayName),
    },
    build: {
      outDir: folder,
      // No sub-folder for assets: MOS serves one flat folder.
      assetsDir: '',
      // There is no index.html; the exposed modules above are the entries.
      // File names carry no content hash. MOS's frontend keeps a plugin's
      // remoteEntry.js in the open tab's memory once it has loaded it (for
      // the Dashboard card, say); after an update that old entry still asks
      // for its own chunk names, and with hashed names those files are gone,
      // so MOS shows "Component could not be loaded" until a reload. Fixed
      // names always exist. MOS sends no-store for /_plugins/, so the browser
      // does not cache them either (docs/mos-platform-notes.md).
      rollupOptions: {
        input: {},
        output: {
          entryFileNames: '[name].js',
          chunkFileNames: '[name].js',
          assetFileNames: '[name][extname]',
        },
      },
      // The remote entry uses top-level await, which older targets lack.
      target: 'esnext',
      // One style sheet, so that MOS has one file to load with the page.
      cssCodeSplit: false,
      // Readable output: the shipped page can be compared with its source.
      minify: false,
      // The licences of everything bundled, shipped next to the page.
      license: { fileName: 'UI-LICENSES.md' },
    },
  };
  // For `npm run dev` only: MOS_DEV_PROXY=<address of a MOS server> passes
  // API calls on to it. No address is written here.
  const mos = process.env.MOS_DEV_PROXY;
  if (mos) config.server = { proxy: { '/api': { target: mos, changeOrigin: true } } };
  return config;
});
