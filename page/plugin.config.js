// MOS reads this file with regular expressions (the first `name:`, `version:`
// and `displayName:` found), so keep those keys as plain string literals and
// keep `name` first. The name is also MOS's folder name for the plugin, and it
// must equal the repository name without its `mos-` prefix (see
// docs/mos-platform-notes.md, "Plugin name"). VERSION at the repository root is the source of truth;
// `make check-version` fails if `version` here differs.
const translations = {
  en: {
    displayName: 'MOS NodeControl',
    description: 'One control for independent MOS servers',
  },
};

export default {
  name: 'nodecontrol',
  displayName: translations.en.displayName,
  description: translations.en.description,
  version: '0.9.15',
  author: 'StarlightDaemon',
  homepage: 'https://github.com/StarlightDaemon/mos-nodecontrol',
  category: ['System'],
  architecture: ['amd64'],
  repository: 'https://github.com/StarlightDaemon/mos-nodecontrol',
  support: 'https://github.com/StarlightDaemon/mos-nodecontrol/issues',
  // A card on the MOS Dashboard (src/Widget.vue, exposed as ./Widget).
  widget: true,
  translations,
  commands: [
    {
      name: 'nodecontrol-ctl',
      executable: '/usr/bin/plugins/nodecontrol-ctl',
      description: 'Report the NodeControl agent status as JSON',
    },
  ],
};
