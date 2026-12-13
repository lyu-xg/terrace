#!/bin/sh
# Open from Finder to sign in the runner's Codex for the default installation.
# install.sh puts terrace in ~/.local/bin; a copy in ~/bin is also accepted.
set -u
fail() {
	printf 'Terrace runner login: %s\n' "$1" >&2
	exit 1
}
case "${HOME-}" in
/?*) ;;
*) fail "HOME is not an absolute path." ;;
esac
cd -- "$HOME" || fail "cannot open your home folder."
bin=
for candidate in "$HOME/.local/bin/terrace" "$HOME/bin/terrace"; do
	[ -e "$candidate" ] || continue
	[ -f "$candidate" ] && [ -x "$candidate" ] && [ -O "$candidate" ] ||
		fail "$candidate is not an executable file you own."
	if [ -z "$bin" ]; then
		bin=$candidate
	elif ! [ "$bin" -ef "$candidate" ]; then
		fail "found different copies in ~/.local/bin and ~/bin. Remove the stale one and open this file again."
	fi
done
[ -n "$bin" ] || fail "terrace is not installed in ~/.local/bin or ~/bin. Install it with install.sh, then open this file again."
export PATH="$HOME/.local/bin:$HOME/bin:/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin"
exec "$bin" runner login codex
