#!/bin/bash
# shellcheck disable=SC2016  # single-quoted bash -c bodies and ls on known directories are intentional here
# Checks the metadata files MOS and the Hub read, using the same regular
# expressions MOS's installer uses (mos-api src/services/plugins.service.js).
set -uo pipefail
# shellcheck source=tests/lib.sh
. "$(dirname "${BASH_SOURCE[0]}")/lib.sh"
cd "$ROOT" || exit 2

VERSION=$(tr -d '[:space:]' <VERSION)
check "VERSION is plain X.Y.Z (no v prefix, no suffix)" bash -c '[[ $1 =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]]' _ "$VERSION"

# The installer takes the first match of each pattern in page/plugin.config.js.
parsed=$(node -e '
  const c = require("fs").readFileSync("page/plugin.config.js", "utf8");
  const m = (re) => { const r = c.match(re); return r ? r[1] : ""; };
  console.log([
    m(/name:\s*[\x27"]([^\x27"]+)[\x27"]/),
    m(/version:\s*[\x27"]([^\x27"]+)[\x27"]/),
    m(/displayName:\s*[\x27"]([^\x27"]+)[\x27"]/),
  ].join("|"));
')
IFS='|' read -r cfg_name cfg_version cfg_display <<<"$parsed"
check "installer reads name 'nodecontrol' from plugin.config.js" test "$cfg_name" = nodecontrol
check "plugin name has no spaces" bash -c '[[ $1 != *" "* ]]' _ "$cfg_name"
check "plugin.config.js version ($cfg_version) matches VERSION ($VERSION)" test "$cfg_version" = "$VERSION"
check "installer reads displayName 'MOS NodeControl'" test "$cfg_display" = "MOS NodeControl"

# MOS installs the extra packages named in the root "packages" file; it drops
# any line that doesn't match this token pattern (plugins.service.js).
pkg_tokens=$(grep -vE '^[[:space:]]*(#|$)' packages | tr -d '[:blank:]')
check "packages lists zstd and acl" test "$(sort <<<"$pkg_tokens" | tr '\n' ' ')" = "acl zstd "
check "every packages line is a token MOS accepts" bash -c '! grep -vE "^[a-zA-Z0-9][a-zA-Z0-9+._:=~-]*\$" <<<"$1"' _ "$pkg_tokens"

json_ok() { python3 -I -c 'import json,sys; json.load(open(sys.argv[1]))' "$1"; }
check "settings.json is valid JSON" json_ok settings.json
check "maintainer.json is valid JSON" json_ok maintainer.json
check "plugins/mos-nodecontrol.json is valid JSON" json_ok plugins/mos-nodecontrol.json

hub_field() { python3 -I -c 'import json,sys; v=json.load(open(sys.argv[1]))[sys.argv[2]]; print(v if isinstance(v,str) else ",".join(v))' plugins/mos-nodecontrol.json "$1"; }
cfg_repo=$(sed -n "s/^ *repository: '\([^']*\)'.*/\1/p" page/plugin.config.js | head -n 1)
check "hub repository matches plugin.config.js repository" test "$(hub_field repository)" = "$cfg_repo"
check "hub architecture lists amd64" grep -qw amd64 <<<"$(hub_field architecture)"
check "hub category uses an allowed, case-sensitive value" grep -qxE 'AI|Backup|Crypto|Downloader|Driver|Game Server|Home Automation|Hosting|Media|Monitoring|Network|Productivity|Security|System|Utilities|Misc' <<<"$(hub_field category)"
check "hub name, description and category are present" test -n "$(hub_field name)$(hub_field description)$(hub_field category)"

# MOS derives a name from the repository (minus a leading mos-) for its
# already-installed check and uses plugin.config.js's name for the folder. They
# must agree (docs/mos-platform-notes.md, "Plugin name").
check "plugin name equals the repository name without its mos- prefix" test "$cfg_name" = "$(basename "$cfg_repo" | sed 's/^mos-//')"

# Hub detects an installed plugin by comparing repository URLs.
check "repository URL names the decided public repository" test "$cfg_repo" = "https://github.com/StarlightDaemon/mos-nodecontrol"

finish
