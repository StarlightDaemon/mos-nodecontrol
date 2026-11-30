// MOS reads this file with regular expressions (the first `name:`, `version:`
// and `displayName:` found), so keep those keys as plain string literals and
// keep `name` first. VERSION at the repository root is the source of truth;
// `make check-version` fails if `version` here differs.
const translations = {
  en: {
    displayName: 'MOS NodeControl',
    description: 'One control for independent MOS servers',
  },
};

export default {
  name: 'mos-nodecontrol',
  displayName: translations.en.displayName,
  description: translations.en.description,
  version: '0.0.1',
  author: 'StarlightDaemon',
  homepage: 'https://github.com/StarlightDaemon/mos-nodecontrol',
  category: ['System'],
  architecture: ['amd64'],
  repository: 'https://github.com/StarlightDaemon/mos-nodecontrol',
  support: 'https://github.com/StarlightDaemon/mos-nodecontrol/issues',
  translations,
  commands: [
    {
      name: 'nodecontrol-ctl',
      executable: '/usr/bin/plugins/nodecontrol-ctl',
      description: 'Report the NodeControl agent status as JSON',
    },
  ],
};
