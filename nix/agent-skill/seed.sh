#!/usr/bin/env bash
set -eu
umask 077

home=$1
source_dir=$2
instructions=$3
template=$4

link_if_missing() {
  local source=$1 target=$2
  if [ ! -e "$target" ] && [ ! -L "$target" ]; then
    ln -sT -- "$source" "$target" || test -e "$target" || test -L "$target"
  fi
}

directory=$home/.agents/skills
legacy_dir=$home/.claude/skills
mkdir -p "$directory"
for skill in yeet yeet-os; do
  link_if_missing "$source_dir/$skill" "$directory/$skill"

  legacy_link=$legacy_dir/$skill
  if [ ! "$legacy_dir" -ef "$directory" ] &&
    [ "$(readlink -- "$legacy_link" 2>/dev/null || true)" = "$source_dir/$skill" ]; then
    unlink -- "$legacy_link"
  fi
done

codex_home=$home/.codex
mkdir -p "$codex_home"
link_if_missing "$instructions" "$codex_home/AGENTS.md"

# Remember seeding even if the operator later removes the template.
state_dir=$home/.local/state/yeet-os
initialized=$state_dir/agent-instructions-initialized
if [ ! -e "$initialized" ] && [ ! -L "$initialized" ]; then
  mkdir -p "$state_dir"
  local_file=$codex_home/AGENTS.local.md
  if [ ! -e "$local_file" ] && [ ! -L "$local_file" ]; then
    tmp=$(mktemp "$codex_home/.AGENTS.local.md.XXXXXXXX")
    trap 'rm -f -- "$tmp"' EXIT
    cat -- "$template" > "$tmp"
    # Publish the complete template without replacing a concurrent user file.
    ln -T -- "$tmp" "$local_file" || test -e "$local_file" || test -L "$local_file"
  fi
  touch -- "$initialized"
fi
