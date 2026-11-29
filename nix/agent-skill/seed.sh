#!/usr/bin/env bash
set -eu
umask 077

home=$1
source_dir=$2

for app in .agents .claude; do
  directory=$home/$app/skills
  mkdir -p "$directory"
  for skill in yeet yeet-os; do
    link=$directory/$skill
    if [ ! -e "$link" ] && [ ! -L "$link" ]; then
      # The destination may appear after the existence check.
      ln -sT "$source_dir/$skill" "$link" || test -e "$link" || test -L "$link"
    fi
  done
done
