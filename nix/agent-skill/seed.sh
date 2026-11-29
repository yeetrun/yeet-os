#!/usr/bin/env bash
set -eu
umask 077

home=$1
source_dir=$2

directory=$home/.agents/skills
legacy_dir=$home/.claude/skills
mkdir -p "$directory"
for skill in yeet yeet-os; do
  link=$directory/$skill
  if [ ! -e "$link" ] && [ ! -L "$link" ]; then
    # The destination may appear after the existence check.
    ln -sT "$source_dir/$skill" "$link" || test -e "$link" || test -L "$link"
  fi

  legacy_link=$legacy_dir/$skill
  if [ ! "$legacy_dir" -ef "$directory" ] &&
    [ "$(readlink -- "$legacy_link" 2>/dev/null || true)" = "$source_dir/$skill" ]; then
    unlink -- "$legacy_link"
  fi
done
