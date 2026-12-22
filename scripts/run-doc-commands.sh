#!/usr/bin/env bash
# Run all ```bash blocks of a guide, in order and in one shell, in the current folder.
# Usage: run-doc-commands.sh <guide.md>

set -euo pipefail

commands=$(awk '/^```bash$/ {on = 1; next} /^```/ {on = 0} on' "$1")
[ -n "$commands" ] || { echo "no \`\`\`bash blocks in $1" >&2; exit 1; }
bash -euxo pipefail -c "$commands"
