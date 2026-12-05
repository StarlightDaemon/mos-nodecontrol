import { defineConfig } from 'vite';
import vue from '@vitejs/plugin-vue';
import federation from '@originjs/vite-plugin-federation';
import { writeFileSync, mkdirSync } from 'fs';
import { resolve } from 'path';
import pluginConfig from './plugin.config.js';

const PLUGIN_VERSION = process.env.PLUGIN_VERSION || pluginConfig.version;
const PLUGIN_NAME = pluginConfig.name;

// MOS lists installed plugins from /var/www/mos-plugins/<name>/manifest.json.
const generateManifest = () => ({
  name: 'generate-manifest',
  closeBundle() {
    const outDir = resolve(__dirname, `dist/${PLUGIN_NAME}`);
    const manifest = {
      name: pluginConfig.name,
      displayName: pluginConfig.displayName || pluginConfig.name,
      description: pluginConfig.description || '',
      version: PLUGIN_VERSION,
      icon: pluginConfig.icon || '',
      author: pluginConfig.author || '',
      homepage: pluginConfig.homepage || '',
    };
    for (const key of ['category', 'architecture', 'repository', 'support', 'commands']) {
      if (pluginConfig[key]) manifest[key] = pluginConfig[key];
    }
    // MOS shows a card on its own Dashboard for a plugin whose manifest says
    // `widget: true`; it loads the exposed module ./Widget for it.
    if (pluginConfig.widget === true) manifest.widget = true;
    mkdirSync(outDir, { recursive: true });
    writeFileSync(resolve(outDir, 'manifest.json'), JSON.stringify(manifest, null, 2));
  },
});

// For `npm run dev` only: set MOS_DEV_PROXY to a MOS node's address to proxy
// API calls to it. Nothing is hard-coded here.
const devProxy = process.env.MOS_DEV_PROXY;

export default defineConfig({
  server: devProxy ? { proxy: { '/api': { target: devProxy, changeOrigin: true } } } : {},
  define: {
    __PLUGIN_VERSION__: JSON.stringify(PLUGIN_VERSION),
    __PLUGIN_NAME__: JSON.stringify(pluginConfig.displayName),
  },
  plugins: [
    vue(),
    federation({
      name: PLUGIN_NAME,
      filename: 'remoteEntry.js',
      exposes: {
        './Plugin': './src/Plugin.vue',
        './Widget': './src/Widget.vue',
        './Locales': './src/locales/index.js',
      },
      shared: ['vue'],
    }),
    generateManifest(),
  ],
  build: {
    target: 'esnext',
    license: { fileName: 'UI-LICENSES.md' },
    minify: false,
    cssCodeSplit: false,
    outDir: `dist/${PLUGIN_NAME}`,
    assetsDir: '',
    rollupOptions: { input: {} },
  },
});
