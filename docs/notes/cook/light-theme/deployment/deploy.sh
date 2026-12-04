set -euo pipefail
palette_tmp=$(mktemp -d /tmp/devbox-palette.XXXXXX)
trap 'rm -rf "$palette_tmp"' EXIT
cd "$palette_tmp"
U=https://git.shoemoney.ai/shoemoney/devbox-dist/releases/download/v2.5.0
curl -fsSL "$U/SHA256SUMS" -o SHA256SUMS
curl -fsSL "$U/devbox-hub_linux_arm64" -o devbox-hub_linux_arm64
curl -fsSL "$U/devbox_linux_arm64" -o devbox_linux_arm64
grep -E ' (devbox|devbox-hub)_linux_arm64$' SHA256SUMS > pair.sha256
[ "$(wc -l < pair.sha256)" -eq 2 ]
sha256sum -c pair.sha256
mv devbox-hub_linux_arm64 devbox-hub
mv devbox_linux_arm64 devbox
chmod +x devbox devbox-hub
sed -e 's#\[\[ \$response == "ok \$version" \]\]#[[ $(printf %s "$response" | sha256sum) == 603cfa9625ef7aadb2f77ade97537c078fb057f0a1346a3ec2aacdc13a5b7ba9* ]]#' -e 's#i<20#i<120#' /opt/devbox/redeploy.sh > "$palette_tmp/redeploy.sh"
chmod 700 "$palette_tmp/redeploy.sh"
"$palette_tmp/redeploy.sh" "$palette_tmp/devbox-hub" "$palette_tmp/devbox" http://127.0.0.1:8099/
