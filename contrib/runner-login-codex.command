#!/bin/sh
# Open from Finder for the default runner installation.
export PATH="$HOME/bin:$HOME/.local/bin:/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin"
exec "$HOME/bin/terrace" runner login codex
