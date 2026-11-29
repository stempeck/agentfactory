#!/bin/sh
# Called by `make install` after it has replaced ~/.local/bin/webui. Each running console of that
# file is launched again with its own factory root; the new build's start-up replaces the old one,
# so this script never signals a process itself.

# A self-hosted runner may share HOME with an operator's factory; CI must not relaunch its console.
if [ -n "${CI:-}" ]; then
	echo "webui-relaunch: CI is set; no console is relaunched"
	exit 0
fi

webui="$HOME/.local/bin/webui"
log="${TMPDIR:-/tmp}/webui.log"
proc="${AF_PROC_ROOT:-/proc}"
relaunched=0

# Mirrors the console's own root resolution (web/internal/config/root.go): AF_ROOT first, the working
# directory when AF_ROOT does not resolve, each walked up, and a .factory-root redirect counts only
# when its target is a factory.
factory_root() {
	dir=$1
	while [ -n "$dir" ]; do
		if [ -f "$dir/.agentfactory/.factory-root" ]; then
			target=$(tr -d '\r' <"$dir/.agentfactory/.factory-root" | sed -e 's/^[ 	]*//' -e 's/[ 	]*$//')
			if [ -n "$target" ] && [ -e "$target/.agentfactory/factory.json" ]; then
				printf '%s\n' "$target"
				return 0
			fi
		fi
		if [ -e "$dir/.agentfactory/factory.json" ]; then
			printf '%s\n' "$dir"
			return 0
		fi
		parent=$(dirname "$dir")
		[ "$parent" = "$dir" ] && return 1
		dir=$parent
	done
	return 1
}

record_pid() {
	sed -n 's/^[ 	]*"pid":[ 	]*\([0-9][0-9]*\).*/\1/p' "$1/.runtime/webui_server.json" 2>/dev/null | head -n 1
}

relaunch() {
	pid=$1
	root=$2
	if [ -z "$root" ]; then
		echo "webui-relaunch: could not read the factory root of the console (pid $pid); it keeps serving the old build"
		return 0
	fi
	if [ "$(record_pid "$root")" != "$pid" ]; then
		echo "webui-relaunch: $root/.runtime/webui_server.json does not name pid $pid; not relaunched, it keeps serving the old build"
		return 0
	fi
	if [ ! -x "$webui" ]; then
		echo "webui-relaunch: $webui is not executable; the console for $root (pid $pid) was not relaunched"
		return 0
	fi
	if command -v setsid >/dev/null 2>&1; then
		AF_ROOT="$root" setsid "$webui" >>"$log" 2>&1 </dev/null &
	else
		AF_ROOT="$root" nohup "$webui" >>"$log" 2>&1 </dev/null &
	fi
	echo "webui-relaunch: relaunched the console for $root (old pid $pid); its output is in $log"
	relaunched=$((relaunched + 1))
}

linux=
for d in "$proc"/[0-9]*; do
	if [ -d "$d" ]; then
		linux=1
		break
	fi
done

if [ -n "$linux" ]; then
	for d in "$proc"/[0-9]*; do
		pid=${d##*/}
		case $pid in *[!0-9]*) continue ;; esac
		exe=$(readlink "$d/exe" 2>/dev/null) || continue
		[ "${exe%" (deleted)"}" = "$webui" ] || continue
		root=
		if [ -r "$d/environ" ]; then
			root=$(factory_root "$(tr '\000' '\n' <"$d/environ" | sed -n 's/^AF_ROOT=//p' | head -n 1)")
		fi
		[ -n "$root" ] || root=$(factory_root "$(readlink "$d/cwd" 2>/dev/null)")
		relaunch "$pid" "$root"
	done
elif command -v pgrep >/dev/null 2>&1 && command -v lsof >/dev/null 2>&1; then
	for pid in $(pgrep -x webui 2>/dev/null); do
		exe=$(lsof -a -p "$pid" -d txt -Fn 2>/dev/null | sed -n '/^ftxt$/,$s/^n//p' | head -n 1)
		[ "$exe" = "$webui" ] || continue
		root=$(factory_root "$(ps -E -p "$pid" -o command= 2>/dev/null | tr ' ' '\n' | sed -n 's/^AF_ROOT=//p' | head -n 1)")
		[ -n "$root" ] || root=$(factory_root "$(lsof -a -p "$pid" -d cwd -Fn 2>/dev/null | sed -n '/^fcwd$/,$s/^n//p' | head -n 1)")
		relaunch "$pid" "$root"
	done
else
	echo "webui-relaunch: $proc holds no processes and pgrep or lsof is not on PATH, so no running console could be found"
fi

[ "$relaunched" -gt 0 ] || echo "webui-relaunch: no running console was replaced"
exit 0
