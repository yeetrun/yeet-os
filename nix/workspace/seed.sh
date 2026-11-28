# Run as the login user. The argument is the directory of starter files.
set -eu
umask 077
workspace="$HOME/yeet-services"
config_dir="${XDG_CONFIG_HOME:-$HOME/.config}/yeet"
state_dir="${XDG_STATE_HOME:-$HOME/.local/state}/yeet-os"
[ ! -e "$state_dir/workspace-initialized" ] || exit 0
mkdir -p "$workspace" "$state_dir"
for file in README.md yeet.toml; do
  cp --update=none --no-preserve=mode "$1/$file" "$workspace/$file"
done

# An existing config (including a Home Manager symlink) or legacy preference
# belongs to the user. Let the CLI handle its normal migration on first use.
if [ ! -e "$config_dir/config.toml" ] && [ ! -L "$config_dir/config.toml" ] &&
   [ ! -e "$HOME/.yeet/prefs.json" ] && cmp -s "$workspace/yeet.toml" "$1/yeet.toml"; then
  yeet config --host=localhost --workspace="$workspace" >/dev/null
fi
touch "$state_dir/workspace-initialized"
