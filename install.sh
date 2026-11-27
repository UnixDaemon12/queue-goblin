#!/usr/bin/env bash
# Installs or upgrades Queue Goblin as a systemd service on Linux. Run it from a
# copy of this repository:
#
#   sudo ./install.sh                 install, or upgrade and keep your settings
#   sudo ./install.sh --no-prompt     the same, without any questions
#   sudo ./install.sh --gui           then add your apps in the browser, under
#                                     Settings (the default: no app questions)
#   sudo ./install.sh --terminal      answer questions here for Sonarr, Radarr
#                                     and Prowlarr instead
#   sudo ./install.sh --binary FILE   use a queue-goblin binary built elsewhere
#   sudo ./install.sh --add-key NAME  store one app's key (typed without echo,
#                                     or piped in), then restart Queue Goblin
#   sudo ./install.sh --uninstall     remove the service and the program
#                                     (settings, keys and data stay)
#   sudo ./install.sh --purge         remove everything: settings, keys, data
#   sudo ./install.sh --undo-rename   go back to the layout from before the
#                                     rename to Queue Goblin (docs/install.md);
#                                     add --force once Queue Goblin was updated
#                                     or its settings or keys changed since
#   sudo ./install.sh --restore TIME  put back the snapshot taken at TIME
#                                     (like 20261124T120000Z) before an
#                                     upgrade: program, settings, keys, data
#                                     (what it replaces is kept as
#                                     *.pre-restore; run it again if it was
#                                     cut short)
#
# Snapshots: before an upgrade replaces the program, and before the rename
# migration moves anything, the script stops Queue Goblin and copies its
# data, settings, sealed keys, unit and program to /var/backups/queue-goblin
# (only root can read it; key files kept in clear are never copied: they
# stay where they are). It keeps the two newest, and while an upgrade has
# not finished (Queue Goblin did not answer after it), the one from before
# it: a rerun takes no other. It checks there is room first, and stops
# before anything is stopped or changed when there is not. There is no
# automatic rollback: after a failed upgrade, --restore puts a snapshot back.
#
# Keys: with systemd 251 or newer, each key is an encrypted systemd
# credential in /etc/queue-goblin/credentials, sealed to this machine's TPM when it
# has one and to its host key. Only systemd decrypts them, for the Queue Goblin
# service alone. With older systemd they are files in /etc/queue-goblin/secrets
# that only root and Queue Goblin can read. Settings saved in the web UI are
# encrypted with a master key the script makes once and keeps the same way.
#
# On a first install with a terminal it asks for the admin password first,
# and installs nothing but Queue Goblin's account and its empty folders until one
# is set (answer n to choose it in the browser with a setup code instead).
#
# It builds Queue Goblin with Go 1.27 or newer if you have it, or else inside the
# same Go container the Dockerfile uses. Queue Goblin runs as its own user, with
# its settings in /etc/queue-goblin and its data in /var/lib/queue-goblin.
set -euo pipefail
umask 077

# rename-compat: begin
# Renamed from Gluarr: on a machine an earlier install.sh set up as Gluarr,
# an install first moves its layout to Queue Goblin's, in one logged step
# that a later run finishes if it was cut short: it stops gluarr.service,
# renames /var/lib/gluarr (only within one file system) and /etc/gluarr,
# writes the settings with QUEUE_GOBLIN_* names (the old file stays beside
# it as gluarr.env.migrated), renames the gluarr account and group, and
# keeps the old unit, drop-in and program as *.migrated. /usr/local/bin/gluarr
# then runs queue-goblin with a notice. A step that fails puts everything
# back; --undo-rename does the same after a finished upgrade.
# rename-compat: end

BIN=/usr/local/bin/queue-goblin
ETC=/etc/queue-goblin
ENVF=$ETC/queue-goblin.env
SECRETS=$ETC/secrets
CREDS=$ETC/credentials
DATA=/var/lib/queue-goblin
UNIT=/etc/systemd/system/queue-goblin.service
DROPINS=/etc/systemd/system/queue-goblin.service.d
DROPIN=$DROPINS/10-credentials.conf
# Snapshots, outside the data and settings folders.
SNAPS=/var/backups/queue-goblin
# rename-compat: begin
# The layout from before the rename to Queue Goblin (1.0), which an install
# moves (migrate_rename) and --undo-rename puts back.
OLD_BIN=/usr/local/bin/gluarr
OLD_ETC=/etc/gluarr
OLD_DATA=/var/lib/gluarr
OLD_UNIT=/etc/systemd/system/gluarr.service
OLD_DROPINS=/etc/systemd/system/gluarr.service.d
OLD_NAME=gluarr
OLD_CREDDIR=/run/credentials/gluarr.service/
NEW_CREDDIR=/run/credentials/queue-goblin.service/
RENAME_STATE=rename-from-gluarr.state
# rename-compat: end

say() { printf '%s\n' "$*"; }
die() {
	printf 'queue-goblin install: %s\n' "$*" >&2
	exit 1
}

# The script's folder, and the script's full path as advice names it,
# quoted for the shell. $0 is as typed: install.sh after sudo bash
# install.sh, or a path with a blank, or one starting with -, which
# dirname and cd take as a path only after --. With CDPATH, cd could go
# to a folder of that name elsewhere, and print it.
HERE=$(CDPATH='' cd -P -- "$(dirname -- "$0")" && pwd) || die "cannot find the folder this script is in"
self=$(printf '%q' "$HERE/${0##*/}")

# valid_name NAME: a key's name is 1 to 40 of a-z, 0-9 and _.
valid_name() { [[ $1 =~ ^[a-z0-9_]{1,40}$ ]]; }

# made_name NAME: NAME has the form of the names this script makes and
# suggests (sonarr_key, nzbget_pass, plex_token). A key pasted where a name
# belongs (many apps' keys are 32 of a-f and 0-9) does not, so it is never
# printed or put in advice: on a command line it would reach the shell's
# history and the process list.
made_name() { [[ $1 =~ ^[a-z0-9_]+_(key|pass|password|token)$ ]]; }

# key_like NAME: NAME looks like a key itself (20 or more letters and digits,
# with no _), not a name for one.
key_like() { [[ $1 =~ ^[a-z0-9]{20,}$ ]]; }

prompt=1
binary=""
action=install
mode=""
keyname=""
restore_ts=""
force=0
while [ $# -gt 0 ]; do
	case $1 in
	--no-prompt) prompt=0 ;;
	--gui) mode=gui ;;
	--terminal) mode=terminal ;;
	--binary)
		# An empty FILE would mean no --binary, and a build from source.
		[ $# -ge 2 ] && [ -n "$2" ] || die "--binary needs a file"
		binary=$2
		shift
		;;
	--add-key)
		[ $# -ge 2 ] || die "--add-key needs a name, like sonarr_key"
		action=add-key
		keyname=$2
		shift
		;;
	--uninstall) action=uninstall ;;
	--purge) action=purge ;;
	--undo-rename) action=undo-rename ;;
	--restore)
		[ $# -ge 2 ] || die "--restore needs a snapshot's time, like 20261124T120000Z (sudo ls $SNAPS lists them); nothing was changed"
		action=restore
		restore_ts=$2
		shift
		;;
	--force) force=1 ;;
	-h | --help)
		# From standard input: awk takes a file named like a=b/install.sh
		# for a setting.
		awk 'NR > 1 { if (!/^#/) exit; sub(/^# ?/, ""); print }' <"$0"
		exit 0
		;;
	*) die "unknown option $1 (see --help)" ;;
	esac
	shift
done

# queue-goblin refuses to run with http2debug in GODEBUG (sudo -E can pass it on),
# and with it every check below that runs queue-goblin: the first would wrongly
# say the new program does not run on this machine.
case ${GODEBUG:-} in
*http2debug*) die "GODEBUG has http2debug, which makes Go log passwords, keys and tokens. Remove http2debug from GODEBUG and run the installer again." ;;
esac

[ "$(id -u)" -eq 0 ] || die "run it as root: sudo $self"
[ "$(uname -s)" = Linux ] || die "this script is for Linux; elsewhere, use the container (docs/install.md)"
command -v systemctl >/dev/null && [ -d /run/systemd/system ] ||
	die "systemd is not running here; use the container instead (docs/install.md)"
[ -t 0 ] && [ -r /dev/tty ] || prompt=0
if [ "$action" = install ] && [ "$mode" = terminal ] && [ "$prompt" -eq 0 ]; then
	die "--terminal asks questions: run it on a terminal, without --no-prompt"
fi
# An install takes these from beside the script, so a script copied
# alone (or piped into bash) stops before it does anything.
if [ "$action" = install ] && { [ ! -f "$HERE/packaging/queue-goblin.env" ] || [ ! -f "$HERE/packaging/queue-goblin.service" ]; }; then
	die "there is no packaging/queue-goblin.env and packaging/queue-goblin.service beside the script in $HERE. Run install.sh from a copy of the whole repository."
fi

# --- snapshots --------------------------------------------------------------

# canon PATH prints PATH, which starts with /, with //, /./ and .. resolved
# and every link followed, also through parts that are not there yet (a key
# file a run is about to make): a link made before the run is followed to
# where it leads. It fails after 40 links (a loop), as the kernel would.
canon() {
	local rest=$1 out="" part target n=0
	case $rest in /*) ;; *) return 1 ;; esac
	while :; do
		while [ "${rest#/}" != "$rest" ]; do rest=${rest#/}; done
		[ -n "$rest" ] || break
		part=${rest%%/*}
		case $rest in */*) rest=${rest#*/} ;; *) rest="" ;; esac
		case $part in
		.) continue ;;
		..)
			out=${out%/*}
			continue
			;;
		esac
		if [ -L "$out/$part" ]; then
			n=$((n + 1))
			[ "$n" -le 40 ] || return 1
			target=$(readlink -- "$out/$part") || return 1
			case $target in /*) out="" ;; esac
			rest=$target/$rest
		else
			out=$out/$part
		fi
	done
	printf '%s\n' "${out:-/}"
}

# A snapshot is a folder $SNAPS/TIME-VERSION (0700, root's) holding what an
# upgrade or the rename could change: data/ (the data folder), etc/ (the
# settings folder, but never secrets/, whose key files are in clear, nor
# the record of the move), unit, dropins/ and bin (the program), and
# MANIFEST, written last. It is copied into .partial-NAME and renamed into
# place only once complete, so a run cut short leaves no half snapshot
# that counts as one. The two newest are kept.

# snap_sources LAYOUT sets the paths a snapshot of LAYOUT copies.
snap_sources() {
	s_data=$DATA s_etc=$ETC s_unit=$UNIT s_dropins=$DROPINS s_bin=$BIN
	# rename-compat: begin
	if [ "$1" = gluarr ]; then
		s_data=$OLD_DATA s_etc=$OLD_ETC s_unit=$OLD_UNIT s_dropins=$OLD_DROPINS s_bin=$OLD_BIN
	fi
	# rename-compat: end
}

# phys PATH prints the physical path (links resolved) of PATH's nearest
# folder that is there.
phys() {
	local p=$1
	while [ ! -d "$p" ]; do
		p=${p%/*}
		[ -n "$p" ] || p=/
	done
	(CDPATH='' cd -P -- "$p" && pwd -P)
}

# snap_kept is what snapshot_check's refusals say was left as it was.
snap_kept="nothing was stopped or changed"

# snap_secret_values prints, one a line, the value of every setting that
# names a key file (..._KEY_FILE, ..._PASSWORD_FILE, ..._PASS_FILE,
# ..._TOKEN_FILE and ..._SECRET_FILE: the master key's, the apps' keys and
# the TLS key among them), from the settings files in the settings folder
# and the Environment= lines of the drop-ins, read as systemd reads them:
# blanks, a \r line end and one pair of quotes around a value taken off,
# and in a drop-in each of several assignments, quoted or not.
snap_secret_values() {
	local f
	for f in "$s_etc"/*.env "$s_dropins"/*.conf; do
		[ -f "$f" ] || continue
		awk -v q="'" '
			function emit(a,    i, k, v) {
				i = index(a, "=")
				if (i < 2) return
				k = substr(a, 1, i - 1)
				v = substr(a, i + 1)
				sub(/[ \t]+$/, "", k)
				sub(/^[ \t]+/, "", v)
				sub(/[ \t\r]+$/, "", v)
				if (v ~ /^".*"$/ || v ~ "^" q ".*" q "$") v = substr(v, 2, length(v) - 2)
				if (k ~ /^[A-Za-z0-9_]+_(KEY|PASSWORD|PASS|TOKEN|SECRET)_FILE$/ && v != "") print v
			}
			{ l = $0; sub(/^[ \t]+/, "", l); sub(/\r$/, "", l) }
			l ~ /^[#;]/ { next }
			FILENAME ~ /\.conf$/ {
				if (l !~ /^Environment[ \t]*=/) next
				sub(/^Environment[ \t]*=[ \t]*/, "", l)
				while (l != "") {
					c = substr(l, 1, 1)
					if (c == "\"" || c == q) {
						j = index(substr(l, 2), c)
						if (j == 0) { a = substr(l, 2); l = "" } else { a = substr(l, 2, j - 1); l = substr(l, j + 2) }
					} else if ((j = match(l, /[ \t]/)) > 0) {
						a = substr(l, 1, j - 1); l = substr(l, j + 1)
					} else {
						a = l; l = ""
					}
					emit(a)
					sub(/^[ \t]+/, "", l)
				}
				next
			}
			{ emit(l) }' "$f"
	done
}

# snap_secrets sets snap_keep to the key files inside the settings folder
# that a setting names (their paths below it, by any spelling or link:
# canon), which a snapshot leaves out and a restore leaves where they are,
# and stops when one is inside the data folder: a snapshot of the data
# would hold that key in clear. A bare name is a credential's, not a file.
snap_secrets() {
	local v c pe pd rel
	snap_keep=""
	pe=$(canon "$s_etc") || pe=$s_etc
	pd=$(canon "$s_data") || pd=$s_data
	while IFS= read -r v; do
		case $v in
		/*) ;;
		%*) continue ;;
		*/*) v="/${v}" ;;
		*) continue ;;
		esac
		c=$(canon "$v") || c=$v
		case $c in
		"$pd"/*)
			die "a setting names a key file inside $s_data (its value is not shown), so a snapshot of the data would hold that key in clear (and a key beside the data protects nothing). Move the key out of $s_data and change the setting, then run this again; $snap_kept"
			;;
		"$pe"/*)
			rel=${c#"$pe"/}
			case $rel in
			secrets/*) ;;
			*[[:space:]]* | *[!A-Za-z0-9._/@+-]*)
				die "a setting names a key file in $s_etc whose name holds a blank or an odd character, which a snapshot cannot leave out safely. Rename the file and change the setting, then run this again; $snap_kept"
				;;
			*) case " $snap_keep " in *" $rel "*) ;; *) snap_keep="$snap_keep $rel" ;; esac ;;
			esac
			;;
		esac
	done < <(snap_secret_values)
	snap_keep=${snap_keep# }
}

# snapshot_check LAYOUT stops, before anything is stopped or changed, when
# a snapshot of LAYOUT could not be taken safely: $SNAPS is a link or
# inside the data or settings folder, the data or settings folder is a
# link (a copy would hold only the link), a key file a setting names is
# inside the data folder (snap_secrets), there is not room for it (its
# size, a tenth more, and 10 MB), or a snapshot from this second is there.
# It sets snap_ts, the new snapshot's time, and snap_keep.
snapshot_check() {
	local need=0 kb avail p sp
	snap_sources "$1"
	if [ -L "$SNAPS" ] || { [ -e "$SNAPS" ] && [ ! -d "$SNAPS" ]; }; then
		die "$SNAPS, where snapshots go, is not a folder (a link?); remove it, then run this again; $snap_kept"
	fi
	for p in "$s_data" "$s_etc"; do
		if [ -L "$p" ]; then
			die "$p is a link (to a folder on another disk?), and a snapshot would copy only the link, not what it holds. Mount that disk at $p instead of linking to it, then run this again; $snap_kept"
		fi
	done
	sp=$(phys "$SNAPS")/
	for p in "$s_data" "$s_etc"; do
		[ -d "$p" ] || continue
		case $sp in "$(phys "$p")"/*)
			die "$SNAPS, where snapshots go, is inside $p, so a snapshot would copy itself; $snap_kept" ;;
		esac
	done
	snap_secrets
	for p in "$s_data" "$s_etc" "$s_unit" "$s_dropins" "$s_bin"; do
		[ -e "$p" ] || continue
		kb=$({ du -sk -- "$p" 2>/dev/null || true; } | awk 'NR == 1 { print $1 }')
		case $kb in "" | *[!0-9]*) die "cannot tell the size of $p for the snapshot; $snap_kept" ;; esac
		need=$((need + kb))
	done
	need=$((need + need / 10 + 10240))
	avail=$({ df -Pk -- "$(phys "$SNAPS")" 2>/dev/null || true; } | awk 'NR == 2 { print $4 }')
	case $avail in "" | *[!0-9]*) die "cannot tell how much space is free for the snapshot in $SNAPS; $snap_kept" ;; esac
	if [ "$avail" -lt "$need" ]; then
		die "not enough free space for the snapshot taken before Queue Goblin's files change: it needs about $((need / 1024 + 1)) MB in $SNAPS, and $((avail / 1024)) MB is free. Free some space (an old snapshot there can go), then run this again; $snap_kept"
	fi
	snap_ts=$(date -u +%Y%m%dT%H%M%SZ)
	[[ $snap_ts =~ ^[0-9]{8}T[0-9]{6}Z$ ]] || die "cannot read the time for the snapshot's name; $snap_kept"
	if compgen -G "$SNAPS/$snap_ts-*" >/dev/null; then
		die "a snapshot from this second ($snap_ts) is already in $SNAPS; run this again in a moment; $snap_kept"
	fi
}

# snapshot_take LAYOUT REASON WAS_ENABLED WAS_ACTIVE copies LAYOUT's files
# into a new snapshot named after snap_ts (snapshot_check, which runs first,
# sets it and snap_keep), and sets snap_name; then only the two newest
# stay. It returns 1, leaving no half snapshot, when a copy fails.
snapshot_take() {
	local layout=$1 ts=$snap_ts ver name part e k fmt=none keys=creds
	snap_sources "$layout"
	install -d -m 0700 -o root -g root "$SNAPS" || return 1
	for e in "$SNAPS"/.partial-*; do
		[ -e "$e" ] || continue
		rm -rf -- "$e" || return 1
	done
	[[ $ts =~ ^[0-9]{8}T[0-9]{6}Z$ ]] || return 1
	# A snapshot copies the installed program; it must not execute it as root
	# just for an optional label. Legacy rename reaches here before account
	# validation and privilege helpers, so use the existing unknown fallback.
	ver=unknown
	name=$ts-${ver:-unknown}
	if compgen -G "$SNAPS/$ts-*" >/dev/null; then
		say "A snapshot from this second ($ts) is already in $SNAPS; run this again in a moment." >&2
		return 1
	fi
	part=$SNAPS/.partial-$name
	install -d -m 0700 -o root -g root "$part" || return 1
	if [ -d "$s_data" ]; then
		cp -a -- "$s_data" "$part/data" || { rm -rf -- "$part"; return 1; }
		if [ -f "$s_data/FORMAT" ] && [ ! -L "$s_data/FORMAT" ]; then
			fmt=$(head -c 16 -- "$s_data/FORMAT" | head -n 1 | tr -cd '0-9')
			fmt=${fmt:-none}
		fi
	fi
	if [ -d "$s_etc" ]; then
		install -d -m 0700 -o root -g root "$part/etc" || { rm -rf -- "$part"; return 1; }
		for e in "$s_etc"/* "$s_etc"/.[!.]* "$s_etc"/..?*; do
			[ -e "$e" ] || [ -L "$e" ] || continue
			case ${e##*/} in secrets | "$RENAME_STATE" | .*.new) continue ;; esac
			cp -a -- "$e" "$part/etc/" || { rm -rf -- "$part"; return 1; }
		done
		# Key files a setting names, kept in clear: never copied.
		for k in $snap_keep; do
			rm -rf -- "${part:?}/etc/$k" || { rm -rf -- "$part"; return 1; }
		done
		[ ! -d "$s_etc/secrets" ] || keys=files
	fi
	if [ -e "$s_unit" ]; then cp -a -- "$s_unit" "$part/unit" || { rm -rf -- "$part"; return 1; }; fi
	if [ -e "$s_dropins" ]; then cp -a -- "$s_dropins" "$part/dropins" || { rm -rf -- "$part"; return 1; }; fi
	if [ -f "$s_bin" ] && ! is_shim "$s_bin"; then cp -a -- "$s_bin" "$part/bin" || { rm -rf -- "$part"; return 1; }; fi
	if ! { install -m 0600 -o root -g root /dev/null "$part/MANIFEST" &&
		printf 'layout=%s\nreason=%s\nversion=%s\nmade=%s\nformat=%s\nkeys=%s\nkept=%s\nwas_enabled=%s\nwas_active=%s\n' \
			"$layout" "$2" "${ver:-unknown}" "$ts" "$fmt" "$keys" "$snap_keep" "$3" "$4" >>"$part/MANIFEST"; }; then
		rm -rf -- "$part"
		return 1
	fi
	mv -- "$part" "$SNAPS/$name" || { rm -rf -- "$part"; return 1; }
	snap_name=$name
	snapshot_prune "$name"
}

# upgrade_pending prints the snapshot taken before an upgrade that has not
# finished (Queue Goblin did not answer after it), from the record the
# upgrade writes in $SNAPS, if that snapshot is still there.
upgrade_pending() {
	local f=$SNAPS/.upgrade-pending n
	if [ -f "$f" ] && [ ! -L "$f" ]; then
		n=$(awk -F= '$1 == "snapshot" { print substr($0, 10); exit }' "$f")
		if [[ $n =~ ^[0-9]{8}T[0-9]{6}Z-[A-Za-z0-9._+-]+$ ]] && [ -d "$SNAPS/$n" ] && [ ! -L "$SNAPS/$n" ]; then
			printf '%s' "$n"
		fi
	fi
	return 0
}

# snapshot_prune NEW removes all but the two newest snapshots (their names
# start with the time, so they sort by it), but never NEW, the one just
# taken (with the clock set back it would sort oldest), nor the one an
# upgrade that has not finished keeps (upgrade_pending).
snapshot_prune() {
	local all=() d i n=1 pin
	pin=$(upgrade_pending)
	[ -z "$pin" ] || [ "$pin" = "$1" ] || n=0
	for d in "$SNAPS"/[0-9]*T*Z-*; do
		[ -d "$d" ] || continue
		[ "${d##*/}" != "$1" ] && [ "${d##*/}" != "$pin" ] || continue
		all+=("$d")
	done
	for ((i = 0; i < ${#all[@]} - n; i++)); do
		rm -rf -- "${all[$i]}" || say "Could not remove the old snapshot ${all[$i]}; remove it by hand." >&2
	done
}

# snapshot_list prints the snapshots there are, for a message.
snapshot_list() {
	local d out=""
	for d in "$SNAPS"/[0-9]*T*Z-*; do
		[ -d "$d" ] && out="$out ${d##*/}"
	done
	if [ -n "$out" ]; then printf 'Snapshots in %s:%s.' "$SNAPS" "$out"; else printf 'There are no snapshots in %s.' "$SNAPS"; fi
}

# rename-compat: begin
# --- the rename from Gluarr ---------------------------------------------------

# rename_state is the file that records the move: in $ETC once /etc/gluarr
# has moved there, before that in /etc/gluarr. Empty when there is none.
rename_state() {
	if [ -f "$ETC/$RENAME_STATE" ]; then
		printf '%s' "$ETC/$RENAME_STATE"
	elif [ -f "$OLD_ETC/$RENAME_STATE" ]; then
		printf '%s' "$OLD_ETC/$RENAME_STATE"
	fi
}
rename_done() {
	local f
	f=$(rename_state)
	[ -n "$f" ] && grep -qxF -- "$1" "$f"
}
# rename_mark LINE records a step in the state file, once. A move is
# recorded before it is made: the undo of each step checks what is there.
rename_mark() {
	local f
	f=$(rename_state)
	[ -n "$f" ] || return 1
	grep -qxF -- "$1" "$f" || printf '%s\n' "$1" >>"$f"
}
rename_get() {
	local f
	f=$(rename_state)
	[ -n "$f" ] || return 0
	awk -F= -v k="$1" 'index($0, "=") && $1 == k { sub(/^[^=]*=/, ""); print; exit }' "$f"
}
has_group() {
	{ getent group 2>/dev/null || cat /etc/group; } | awk -F: -v n="$1" '$1 == n { f = 1 } END { exit !f }'
}
has_user() { id "$1" >/dev/null 2>&1; }
is_shim() { [ -f "$1" ] && grep -qx '# queue-goblin rename shim' "$1"; }
# same_fs A B: A and B are on one file system, so a rename moves A at once.
same_fs() {
	local a b
	a=$(stat -c %d -- "$1" 2>/dev/null) && b=$(stat -c %d -- "$2" 2>/dev/null) && [ -n "$a" ] && [ "$a" = "$b" ]
}

# rename_pending: this machine still has some of the old layout, or a move
# that was cut short.
rename_pending() {
	[ -e "$OLD_UNIT" ] || [ -e "$OLD_DROPINS" ] || [ -e "$OLD_ETC" ] || [ -e "$OLD_DATA" ] ||
		has_user "$OLD_NAME" || has_group "$OLD_NAME" ||
		{ [ -n "$(rename_state)" ] && ! rename_done complete; }
}

# rename_preflight stops, before anything is stopped or moved, when the
# move could not finish cleanly.
rename_preflight() {
	local pair old new f
	for pair in "$OLD_ETC:$ETC" "$OLD_DATA:$DATA"; do
		old=${pair%%:*} new=${pair#*:}
		[ -e "$old" ] || [ -L "$old" ] || continue
		[ -d "$old" ] && [ ! -L "$old" ] || die "$old is not a folder, so it cannot be moved to $new; nothing was changed"
		if [ -e "$new" ] || [ -L "$new" ]; then
			die "both $old and $new are here. Queue Goblin's layout replaces Gluarr's: move one of them aside (an empty $new can go), then run this again; nothing was changed"
		fi
		same_fs "$old" "${new%/*}" ||
			die "$old is on another file system than ${new%/*}, so it would be copied, not renamed, and a copy cut short could lose data. Move it yourself (or mount it at $new), then run this again; nothing was changed"
	done
	if [ -e "$OLD_UNIT" ] && [ -e "$UNIT" ]; then
		die "both gluarr.service and queue-goblin.service are installed; remove the one you do not use, then run this again; nothing was changed"
	fi
	for f in "$OLD_UNIT" "$OLD_DROPINS"; do
		if [ -e "$f" ] && [ -e "$f.migrated" ]; then
			die "$f.migrated, kept from an earlier rename, is in the way; move it aside, then run this again; nothing was changed"
		fi
	done
	if [ -f "$OLD_BIN" ] && ! is_shim "$OLD_BIN" && [ -e "$OLD_BIN.migrated" ]; then
		die "$OLD_BIN.migrated, kept from an earlier rename, is in the way; move it aside, then run this again; nothing was changed"
	fi
	if has_user "$OLD_NAME" && has_user queue-goblin; then
		die "both a gluarr and a queue-goblin account exist; remove the one Queue Goblin does not use, then run this again; nothing was changed"
	fi
	if has_group "$OLD_NAME" && has_group queue-goblin; then
		die "both a gluarr and a queue-goblin group exist; remove the one Queue Goblin does not use, then run this again; nothing was changed"
	fi
	if [ -d "$OLD_DATA" ] && ! has_user "$OLD_NAME" && ! has_user queue-goblin; then
		die "$OLD_DATA is here but the gluarr account is gone, so its files belong to an account that no longer exists, and a new account could not read them. Make the gluarr account again with the same user ID as the files (ls -ln $OLD_DATA), then run this again; nothing was changed"
	fi
	for f in "$OLD_ETC/gluarr.env" "$ETC/gluarr.env"; do
		[ -e "$f" ] || [ -L "$f" ] || continue
		[ -f "$f" ] && [ ! -L "$f" ] || die "$f is not a plain file, so its settings cannot be rewritten with QUEUE_GOBLIN_* names. Replace it with a copy of the file it points to, then run this again; nothing was changed"
		local both
		both=$(awk '
			{ line = $0; sub(/^[ \t]*/, "", line) }
			line ~ /^GLUARR_[A-Za-z0-9_]+=/ { k = line; sub(/=.*/, "", k); sub(/^GLUARR_/, "", k); old[k] = 1 }
			line ~ /^QUEUE_GOBLIN_[A-Za-z0-9_]+=/ { k = line; sub(/=.*/, "", k); sub(/^QUEUE_GOBLIN_/, "", k); new[k] = 1 }
			END { for (k in old) if (k in new) printf " GLUARR_%s", k }' "$f")
		[ -z "$both" ] || die "$f sets$both under both its GLUARR_ and its QUEUE_GOBLIN_ name. Keep one of each, then run this again; nothing was changed"
	done
	return 0
}

# rename_fail MSG puts back what the move changed, then stops.
rename_fail() {
	local rc=0
	printf 'queue-goblin install: %s; putting the Gluarr layout back\n' "$1" >&2
	undo_rename quiet || rc=$?
	if [ "$rc" -eq 0 ]; then
		die "$1. The Gluarr layout was put back as it was (and gluarr.service started again if it was running); fix that, then run this again"
	fi
	if [ "$rc" -eq 2 ]; then
		die "$1. The Gluarr layout was put back, but $undo_svc (see above; systemctl status gluarr.service says why). The record of the move was kept: fix that, then run sudo $self --undo-rename to finish putting it back, or run this again to finish the move"
	fi
	die "$1. Putting the Gluarr layout back did not finish (see above): check $OLD_ETC, $OLD_DATA, the gluarr account and group, and gluarr.service. The record of the move was kept: fix that, then run sudo $self --undo-rename to finish putting it back, or run this again to finish the move"
}

# rename_moved: a step of the move was made (or begun) already.
rename_moved() {
	local s
	for s in etc env data user group unit dropins bin; do
		if rename_done "$s"; then return 0; fi
	done
	return 1
}

# migrate_rename moves the old layout, each step once and recorded, so a
# run cut short is finished by the next one. Before anything moves, with
# the old service stopped, it takes a snapshot of the old layout, once.
migrate_rename() {
	local home snap=1 en=0 ac=0
	rename_preflight
	# A move begun by an earlier run without one: a snapshot now would not
	# be of the old layout.
	if [ -n "$(rename_get snapshot)" ] || { [ -n "$(rename_state)" ] && rename_moved; }; then snap=0; fi
	if rename_done stopped && [ -e "$OLD_UNIT" ]; then
		snap_kept="nothing more was changed, but gluarr.service is still stopped from the earlier run that was cut short (sudo $self --undo-rename starts it again)"
	fi
	[ "$snap" -eq 0 ] || snapshot_check gluarr
	snap_kept="nothing was stopped or changed"
	say "Queue Goblin replaces Gluarr: moving this machine's Gluarr layout (sudo $self --undo-rename puts it back)."
	# The record is written with its mode, never the umask of the moment:
	# it says what to put back.
	if [ -z "$(rename_state)" ]; then
		if [ -d "$OLD_ETC" ]; then
			install -m 0600 -o root -g root /dev/null "$OLD_ETC/$RENAME_STATE"
		else
			install -d -m 0750 -o root -g root "$ETC"
			install -m 0600 -o root -g root /dev/null "$ETC/$RENAME_STATE"
			rename_mark etc_made
		fi
	fi
	if [ -e "$OLD_UNIT" ] && ! rename_done stopped; then
		if systemctl is-enabled --quiet gluarr.service 2>/dev/null; then rename_mark was_enabled; fi
		if systemctl is-active --quiet gluarr.service 2>/dev/null; then rename_mark was_active; fi
		say "  Stopping gluarr.service."
		systemctl stop gluarr.service || rename_fail "systemctl cannot stop gluarr.service"
		rename_mark stopped
	elif [ -e "$OLD_UNIT" ] && systemctl is-active --quiet gluarr.service 2>/dev/null; then
		# Stopped by a run cut short, but running again since (started by
		# hand, or at boot): stop it again before anything more moves, and
		# record whether it was enabled too, so going back enables it.
		if systemctl is-enabled --quiet gluarr.service 2>/dev/null; then rename_mark was_enabled; fi
		rename_mark was_active
		say "  Stopping gluarr.service again."
		systemctl stop gluarr.service || rename_fail "systemctl cannot stop gluarr.service"
	fi
	if [ "$snap" -eq 1 ]; then
		rename_done was_enabled && en=1
		rename_done was_active && ac=1
		say "  Taking a snapshot of the Gluarr layout in $SNAPS."
		snapshot_take gluarr rename "$en" "$ac" || rename_fail "cannot write the snapshot in $SNAPS (is the disk full?)"
		rename_mark "snapshot=$snap_name"
		say "  Snapshot: $SNAPS/$snap_name."
	fi
	if [ -d "$OLD_ETC" ] && [ ! -e "$ETC" ]; then
		rename_mark etc
		say "  Moving $OLD_ETC to $ETC."
		mv -- "$OLD_ETC" "$ETC" || rename_fail "cannot move $OLD_ETC to $ETC"
	fi
	if [ -f "$ETC/gluarr.env" ] && [ ! -L "$ETC/gluarr.env" ]; then
		rename_mark env
		say "  Writing $ENVF with QUEUE_GOBLIN_* names (the old file stays as $ETC/gluarr.env.migrated)."
		rm -f -- "${ETC:?}/.queue-goblin.env.new"
		awk -v oe="$OLD_ETC/" -v ne="$ETC/" -v od="$OLD_DATA" -v nd="$DATA" -v oc="$OLD_CREDDIR" -v nc="$NEW_CREDDIR" '
			function swap(s, a, b,    i, out) {
				out = ""
				while ((i = index(s, a)) > 0) { out = out substr(s, 1, i - 1) b; s = substr(s, i + length(a)) }
				return out s
			}
			{
				# Only the setting name, active or commented out; never
				# text in a value or a comment.
				if (match($0, /^[ \t]*(#[ \t]*)?GLUARR_[A-Za-z0-9_]+=/)) {
					i = index($0, "GLUARR_")
					$0 = substr($0, 1, i - 1) "QUEUE_GOBLIN_" substr($0, i + 7)
				}
				$0 = swap($0, oc, nc)
				$0 = swap($0, oe, ne)
				$0 = swap($0, od "/", nd "/")
				if (length($0) > length(od) && substr($0, length($0) - length(od)) == "=" od) $0 = substr($0, 1, length($0) - length(od)) nd
				print
			}' "$ETC/gluarr.env" >"$ETC/.queue-goblin.env.new" || rename_fail "cannot write $ENVF"
		chmod 0600 "$ETC/.queue-goblin.env.new" || rename_fail "cannot write $ENVF"
		mv -f -- "$ETC/.queue-goblin.env.new" "$ENVF" || rename_fail "cannot write $ENVF"
		mv -- "$ETC/gluarr.env" "$ETC/gluarr.env.migrated" || rename_fail "cannot keep $ETC/gluarr.env as gluarr.env.migrated"
	fi
	if [ -d "$OLD_DATA" ] && [ ! -e "$DATA" ]; then
		rename_mark data
		say "  Moving $OLD_DATA to $DATA."
		mv -- "$OLD_DATA" "$DATA" || rename_fail "cannot move $OLD_DATA to $DATA"
	fi
	if has_user "$OLD_NAME" && ! has_user queue-goblin; then
		home=$({ getent passwd "$OLD_NAME" 2>/dev/null || awk -F: -v n="$OLD_NAME" '$1 == n' /etc/passwd; } | head -n 1 | cut -d: -f6)
		[ -n "$(rename_get home)" ] || rename_mark "home=$home"
		rename_mark user
		say "  Renaming the account gluarr to queue-goblin."
		usermod -l queue-goblin -d "$DATA" "$OLD_NAME" || rename_fail "usermod cannot rename the account gluarr"
	fi
	if has_group "$OLD_NAME" && ! has_group queue-goblin; then
		rename_mark group
		say "  Renaming the group gluarr to queue-goblin."
		groupmod -n queue-goblin "$OLD_NAME" || rename_fail "groupmod cannot rename the group gluarr"
	fi
	if [ -e "$OLD_UNIT" ]; then
		rename_mark unit
		say "  Keeping gluarr.service as gluarr.service.migrated."
		systemctl disable gluarr.service >/dev/null 2>&1 || true
		mv -- "$OLD_UNIT" "$OLD_UNIT.migrated" || rename_fail "cannot keep gluarr.service as gluarr.service.migrated"
	fi
	if [ -e "$OLD_DROPINS" ]; then
		rename_mark dropins
		mv -- "$OLD_DROPINS" "$OLD_DROPINS.migrated" || rename_fail "cannot keep gluarr.service.d as gluarr.service.d.migrated"
	fi
	if [ -f "$OLD_BIN" ] && ! is_shim "$OLD_BIN"; then
		rename_mark bin
		mv -- "$OLD_BIN" "$OLD_BIN.migrated" || rename_fail "cannot keep $OLD_BIN as gluarr.migrated"
	fi
	systemctl daemon-reload || true
	rename_mark complete
	renamed_now=1
	say "  Done: the rest of this run installs Queue Goblin."
}

# undo_rename puts back the old layout, from the state file: each step only
# when what it moved is where the move left it. With "quiet", for
# rename_fail, it says nothing and never stops the script: it returns 0
# when everything was put back and gluarr.service runs as before, 2 when
# only enabling or starting gluarr.service failed (undo_svc says which),
# and 1 otherwise.
undo_svc=""
undo_rename() {
	local f d quiet=${1:-} etc_moved=0 etc_made=0 enabled=0 active=0 complete=0 err=0 svc=0 en_fail=0 st_fail=0 home
	f=$(rename_state)
	if [ -z "$f" ]; then
		[ -n "$quiet" ] && return 0
		die "nothing to undo: there is no record of a rename from Gluarr on this machine"
	fi
	if [ -z "$quiet" ] && [ -e "$OLD_ETC" ] && [ -e "$ETC" ]; then
		die "both $OLD_ETC and $ETC are here; move one aside, then run this again; nothing was changed"
	fi
	[ -n "$quiet" ] || [ "$force" -eq 1 ] || undo_stale "$f"
	rename_done etc && etc_moved=1
	rename_done etc_made && etc_made=1
	rename_done was_enabled && enabled=1
	rename_done was_active && active=1
	rename_done complete && complete=1
	home=$(rename_get home)
	d=$OLD_ETC
	[ "$f" != "$ETC/$RENAME_STATE" ] || d=$ETC
	[ -n "$quiet" ] || say "Putting back the Gluarr layout."
	if [ -e "$UNIT" ]; then
		systemctl disable --now queue-goblin.service >/dev/null 2>&1 || true
		rm -f -- "${UNIT:?}" || err=1
		rm -rf -- "${DROPINS:?}" || err=1
	fi
	if rename_done bin && [ -f "$OLD_BIN.migrated" ]; then
		{ rm -f -- "${OLD_BIN:?}" && mv -- "$OLD_BIN.migrated" "$OLD_BIN"; } || err=1
	fi
	if [ "$complete" -eq 1 ]; then rm -f -- "${BIN:?}" || err=1; fi
	if rename_done dropins && [ -e "$OLD_DROPINS.migrated" ] && [ ! -e "$OLD_DROPINS" ]; then
		mv -- "$OLD_DROPINS.migrated" "$OLD_DROPINS" || err=1
	fi
	if rename_done unit && [ -e "$OLD_UNIT.migrated" ] && [ ! -e "$OLD_UNIT" ]; then
		mv -- "$OLD_UNIT.migrated" "$OLD_UNIT" || err=1
	fi
	if rename_done group && has_group queue-goblin && ! has_group "$OLD_NAME"; then
		groupmod -n "$OLD_NAME" queue-goblin || err=1
	fi
	if rename_done user && has_user queue-goblin && ! has_user "$OLD_NAME"; then
		if [ -n "$home" ]; then
			usermod -l "$OLD_NAME" -d "$home" queue-goblin || err=1
		else
			usermod -l "$OLD_NAME" queue-goblin || err=1
		fi
	fi
	if rename_done data && [ -d "$DATA" ] && [ ! -e "$OLD_DATA" ]; then
		mv -- "$DATA" "$OLD_DATA" || err=1
	fi
	if rename_done env; then
		rm -f -- "${d:?}/.queue-goblin.env.new" "${d:?}/queue-goblin.env" || err=1
		if [ -f "$d/gluarr.env.migrated" ] && [ ! -e "$d/gluarr.env" ]; then
			mv -- "$d/gluarr.env.migrated" "$d/gluarr.env" || err=1
		fi
	fi
	if [ "$etc_moved" -eq 1 ] && [ -d "$ETC" ] && [ ! -e "$OLD_ETC" ]; then
		mv -- "$ETC" "$OLD_ETC" || err=1
	fi
	systemctl daemon-reload || true
	if [ -e "$OLD_UNIT" ]; then
		if [ "$enabled" -eq 1 ]; then systemctl enable gluarr.service >/dev/null 2>&1 || en_fail=1; fi
		if [ "$active" -eq 1 ]; then systemctl start gluarr.service || st_fail=1; fi
	fi
	if [ "$en_fail" -eq 1 ] && [ "$st_fail" -eq 1 ]; then
		svc=1 undo_svc="gluarr.service could not be enabled again and did not start again"
	elif [ "$en_fail" -eq 1 ]; then
		svc=1 undo_svc="gluarr.service could not be enabled again, so it will not start at boot"
	elif [ "$st_fail" -eq 1 ]; then
		svc=1 undo_svc="gluarr.service did not start again"
	fi
	# Every step is back but the service: the record now says only that,
	# so a later install stops gluarr.service and moves everything afresh,
	# and a later --undo-rename only enables and starts it.
	if [ "$err" -eq 0 ] && [ "$svc" -eq 1 ]; then
		f=$(rename_state)
		if [ -n "$f" ]; then
			if ! { install -m 0600 -o root -g root /dev/null "$f.new" && { grep -xE 'was_enabled|was_active|etc_made' -- "$f" || true; } >>"$f.new" && mv -f -- "$f.new" "$f"; }; then
				rm -f -- "$f.new"
				err=1
			fi
		fi
	fi
	# The record goes only when every step above succeeded, the last start
	# included, so a later --undo-rename (or install) can finish the job.
	# The /etc move-back may have carried it to $OLD_ETC: look it up again.
	if [ "$err" -eq 0 ] && [ "$svc" -eq 0 ]; then
		f=$(rename_state)
		if [ -n "$f" ]; then rm -f -- "${f:?}" || err=1; fi
		if [ "$err" -eq 0 ] && [ "$etc_made" -eq 1 ]; then rmdir -- "$ETC" 2>/dev/null || true; fi
	fi
	renamed_now=0
	if [ -n "$quiet" ]; then
		[ "$err" -eq 0 ] || return 1
		[ "$svc" -eq 0 ] || return 2
		return 0
	fi
	[ "$err" -eq 0 ] || die "some steps could not be undone (see above): check $OLD_ETC, $OLD_DATA, the gluarr account and group, and gluarr.service. The record of the move was kept, so running sudo $self --undo-rename again tries the rest"
	[ "$svc" -eq 0 ] || die "the Gluarr layout is back, but $undo_svc (see above; systemctl status gluarr.service says why). The record of the move was kept, so running sudo $self --undo-rename again tries that again"
	say "The rename was undone: Gluarr's layout is back as it was, and gluarr.service runs as before. Install a Gluarr release to use it."
}

# bin_print fingerprints the installed program.
bin_print() { cksum <"$BIN" | awk '{ print $1 "-" $2 }'; }

# undo_stale F stops --undo-rename, before it changes anything, when going
# back would lose something: Queue Goblin was updated after the rename
# (Gluarr's program would run on data a newer release wrote), its settings
# changed or keys were added since (Gluarr's settings have neither), or the
# upgrade turned Gluarr's key files into encrypted credentials (Gluarr's
# settings name the files in active lines; a comment that names one is not
# read). F is the record of the move; the run that
# moved the layout wrote it last.
undo_stale() {
	local f=$1 d why="" rec k added="" gone=""
	d=$OLD_ETC
	[ "$f" != "$ETC/$RENAME_STATE" ] || d=$ETC
	rec=$(rename_get program)
	if [ -n "$rec" ] && [ -f "$BIN" ] && [ "$(bin_print)" != "$rec" ]; then
		why="$why Queue Goblin was updated after the rename, and Gluarr's program would run on data a newer release wrote."
	fi
	if [ -f "$ENVF" ] && [ "$ENVF" -nt "$f" ]; then
		why="$why $ENVF changed after the rename; Gluarr's settings ($d/gluarr.env.migrated) do not have those changes."
	fi
	for k in "$CREDS"/* "$SECRETS"/*; do
		if [ -e "$k" ] && [ "$k" -nt "$f" ]; then added="$added ${k##*/}"; fi
	done
	[ -z "$added" ] || why="$why Keys were added after the rename ($added ), and Gluarr's settings do not load them."
	for k in $({ cat -- "$d/gluarr.env.migrated" "$OLD_DROPINS.migrated"/*.conf 2>/dev/null || true; } | grep -v -- '^[[:space:]]*#' | grep -o -- "$OLD_ETC/secrets/[A-Za-z0-9_.-]*" | awk '!seen[$0]++'); do
		[ -e "$d/secrets/${k##*/}" ] || gone="$gone ${k##*/}"
	done
	[ -z "$gone" ] || why="$why The upgrade moved the key files$gone into encrypted credentials in $CREDS, and Gluarr's settings name the files, which are gone."
	[ -z "$why" ] || die "not undoing the rename, and nothing was changed:$why To undo it anyway, run sudo $self --undo-rename --force, then fix those by hand"
}

# rename_left: on the way out, after a move this run made but before the
# new service runs.
renamed_now=0
finished=0
rename_left() {
	if [ "$renamed_now" -eq 1 ] && [ "$finished" -eq 0 ]; then
		printf "queue-goblin install: the Gluarr layout was moved to Queue Goblin's, but the install stopped before Queue Goblin ran. Run this again to finish, or %s --undo-rename to go back.\n" "$self" >&2
	fi
}

# snap_left: on the way out, when this run stopped Queue Goblin for a
# snapshot but stopped before it replaced the program: start it, as it
# was. Once the program is replaced, it is never started on the way out
# (it would run the new program with the old unit and drop-in):
# upgrade_left says what to do instead.
snap_stopped=0
snap_left() {
	[ "$snap_stopped" -eq 1 ] || return 0
	if systemctl start queue-goblin.service; then
		printf 'queue-goblin install: Queue Goblin, stopped for the snapshot, was started again.\n' >&2
	else
		printf 'queue-goblin install: Queue Goblin, stopped for the snapshot, did not start again (systemctl status queue-goblin says why).\n' >&2
	fi
}
upgrade_hint=0
upgrade_left() {
	[ "$upgrade_hint" -eq 1 ] && [ "$finished" -eq 0 ] || return 0
	printf 'queue-goblin install: the upgrade stopped after the new program was installed, so Queue Goblin was not started on it. There is no automatic rollback: run this again to finish, or sudo %s --restore %s puts back the snapshot taken before the upgrade.\n' "$self" "${snap_name%%-*}" >&2
}

if [ "$action" = undo-rename ]; then
	undo_rename
	exit 0
fi
if rename_pending; then
	case $action in
	add-key) die "this machine still has Gluarr's layout. Run sudo $self first: it moves it to Queue Goblin's; then add the key" ;;
	install) migrate_rename ;;
	esac
fi
# rename-compat: end

# Keys are encrypted systemd credentials when systemd can, else files only
# root and Queue Goblin can read. Credentials came in systemd 250, but the %d the
# drop-in uses for their folder in 251. Under pipefail a failing command
# in a pipeline would end the script without a word, so a command whose
# output is only a hint gets "|| true".
sdver=$({ systemctl --version 2>/dev/null || true; } | awk 'NR == 1 {print $2 + 0}')
sdver=${sdver:-0}
creds=0
if [ "$sdver" -ge 251 ] && command -v systemd-creds >/dev/null; then
	creds=1
elif [ "$action" = install ] || [ "$action" = add-key ]; then
	if compgen -G "$CREDS/*.cred" >/dev/null; then
		die "$CREDS holds encrypted keys, but this systemd ($sdver) cannot hand them to Queue Goblin: it needs systemd 251 or newer with systemd-creds"
	fi
fi

# The temporary folder, for an install or --add-key only (below).
tmp=""
# The credential probe's folder in /run, once creds_work has made it.
probe=""
# The key files whose credentials are in place but which are not removed
# yet (migrate_secrets): if the script stops then, it says so on the way out.
moving=""
left_behind() {
	[ -z "$moving" ] ||
		printf 'queue-goblin install: these key files are still in %s beside their encrypted copies in %s:%s; run this again to finish moving them\n' "$SECRETS" "$CREDS" "$moving" >&2
}
# Under set -e an rm that fails would end the trap there, before
# left_behind, and end the script with 1.
trap 'if [ -n "$tmp$probe" ]; then rm -rf -- ${tmp:+"$tmp"} ${probe:+"$probe"} || true; fi; left_behind; rename_left; snap_left; upgrade_left' EXIT
# GNU mktemp takes TMPDIR as it is, and the folder's path goes on to Go's
# GOPATH and Docker's -v, which split it at a colon (Go also refuses a
# relative GOPATH), and to commands that take a relative path starting
# with - for an option. --uninstall and --purge use no temporary folder,
# so they make none, and TMPDIR does not stop them. The advice runs the
# script through bash: env takes a program's path with a = in it for a
# setting.
if [ "$action" = install ] || [ "$action" = add-key ]; then
	tmp=$(mktemp -d)
	case $tmp in
	[!/]* | *:*)
		die "the temporary folder $tmp is not a full path (from /) without a colon, which Go, Docker and this script need. Run this again with TMPDIR set to one, for example: sudo env TMPDIR=/var/tmp bash $self"
		;;
	esac
fi

# Some systems have systemd-creds but cannot hand a credential to a service
# (many containers, LXC among them). Try one before relying on them, as the
# service gets its keys: PID 1 reads the file LoadCredentialEncrypted=
# names. So the probe's file is in a folder of its own in /run, which only
# root can open, and never in TMPDIR, which PID 1 may not see (a mount
# namespace of the script's own) or take as a path: else keys would be
# kept as files for that alone. Without that folder the script cannot
# tell, so it stops.
# shellcheck disable=SC2016 # $CREDENTIALS_DIRECTORY is for the probe's shell
creds_work() {
	local out
	probe=$(mktemp -d /run/queue-goblin-probe.XXXXXXXXXX) ||
		die "cannot make a folder in /run to check that systemd can hand encrypted keys to Queue Goblin; nothing was installed or changed"
	printf 'queue-goblin-probe' | systemd-creds encrypt --name=probe - "$probe/probe.cred" >/dev/null 2>&1 || return 1
	out=$(systemd-run --quiet --wait --pipe --collect -p "LoadCredentialEncrypted=probe:$probe/probe.cred" \
		/bin/sh -c 'cat "$CREDENTIALS_DIRECTORY/probe"' 2>/dev/null) || return 1
	[ "$out" = queue-goblin-probe ]
}

if [ "$creds" -eq 1 ] && { [ "$action" = install ] || [ "$action" = add-key ]; } && ! creds_work; then
	if compgen -G "$CREDS/*.cred" >/dev/null; then
		die "$CREDS holds encrypted keys, but systemd here cannot hand them to a service any more"
	fi
	say "systemd here cannot hand encrypted keys to a service (common in containers such as LXC),"
	say "so keys are kept as files that only root and Queue Goblin can read."
	creds=0
fi

# --- helpers -------------------------------------------------------------------

ask() {
	local answer
	read -r -p "$1: " answer </dev/tty
	printf '%s' "$answer"
}

ask_secret() {
	local answer
	read -r -s -p "$1: " answer </dev/tty
	printf '\n' >/dev/tty
	printf '%s' "$answer"
}

# plain_value VALUE: VALUE holds no quote, backslash or control character.
# systemd reads those in a setting's value otherwise than as typed, and awk
# -v reads a backslash as an escape (a typed \n would start a new setting).
plain_value() {
	case $1 in
	*[\"\'\\[:cntrl:]]*) return 1 ;;
	esac
}

# setting KEY VALUE sets KEY in the settings file, in place of its example.
# A VALUE that is not plain_value is refused, and nothing is written.
setting() {
	local key=$1 value=$2
	plain_value "$value" ||
		die "$key cannot hold a quote, a backslash or a control character, which systemd would read otherwise; nothing was written."
	awk -v k="$key" -v v="$value" '
		!done && ($0 ~ "^#?" k "=") { print k "=" v; done = 1; next }
		{ print }
		END { if (!done) print k "=" v }' "$ENVF" >"$tmp/env"
	cat "$tmp/env" >"$ENVF"
}

# settings prints each setting in the settings file as NAME=VALUE, read as
# systemd reads it (EnvironmentFile=): blank lines and comments (# or ;)
# skipped, and blanks around the name and the value, a \r line end and
# one pair of quotes around the whole value taken off. Escapes, lines
# continued with \, quotes glued to more of the value or left open, and a
# \r inside a line are left as they are: check_escapes stops where that
# could matter.
settings() {
	awk -v q="'" '{
		sub(/^[ \t]+/, "")
		i = index($0, "=")
		if (i < 2 || /^[#;]/) next
		k = substr($0, 1, i - 1)
		v = substr($0, i + 1)
		sub(/[ \t]+$/, "", k)
		sub(/^[ \t]+/, "", v)
		sub(/[ \t\r]+$/, "", v)
		if (v ~ /^".*"$/ || v ~ "^" q ".*" q "$") v = substr(v, 2, length(v) - 2)
		print k "=" v
	}' "$ENVF"
}

# get_setting KEY prints KEY's value from the settings file (the last one,
# as for systemd).
get_setting() {
	settings | awk -v k="$1" 'index($0, k "=") == 1 { v = substr($0, length(k) + 2) } END { print v }'
}

# last_settings prints each setting once, with its last value (the one
# systemd keeps), in the order of their first lines.
last_settings() {
	settings | awk -F= '!($1 in v) { o[++n] = $1 } { v[$1] = substr($0, length($1) + 2) } END { for (i = 1; i <= n; i++) print o[i] "=" v[o[i]] }'
}

# check_escapes stops when key files could still move into credentials
# (systemd 251 or newer, and $SECRETS is there: migrate_secrets) and the
# settings file has a line that settings does not read as systemd does, so
# a key file that systemd hands to Queue Goblin could look unnamed and be
# removed. systemd's parser (by its source, the same in this from 249 to
# 257 but for comments) reads master\_key as master_key, joins a line
# ending in \ to the next (a comment too, before 254), reads "a"b, "a" "b"
# and ''ab as ab, goes on past the line end with a quote left open (an
# escaped one, \", does not close it), and ends a line at a \r. So a line
# stops it with a \r before its end; a comment ending in \; or a value
# (after the first = past the name's first character, as systemd splits a
# line) that has a \ outside single quotes, or starts with a quote and is
# not one pair of that quote around the rest. A \ in single quotes stays
# as it is, and a quote inside a value that does not start with one, or
# one of the other kind inside quotes, is kept: those are read alike. A
# value with no / in it that does not run on into the next line (odd_lines)
# is left too: read either way it names no file (same_file), so a password
# holding both ' and \ can be written as systemd reads it. It names the
# lines by number only: a line may hold a key.
check_escapes() {
	[ "$creds" -eq 1 ] && [ -d "$SECRETS" ] && [ -f "$ENVF" ] || return 0
	odd_stop "$(odd_lines 0)" "which key files in $SECRETS a setting names"
}

# odd_lines KEYS prints the numbers of the settings file's lines that
# settings does not read as systemd does (check_escapes says how), joined
# by ", ". With KEYS 1 only those that change which key a setting names: a
# \r inside any line (systemd ends the line there, so what follows is a
# setting of its own), a comment ending in \ or a value that runs on into
# the next line (on: a \ at its end, or a quote left open), which hides
# that line from systemd, and a key setting's value (the master key's, the
# read token's or an app's) with a \ outside single quotes or a quote that
# does not wrap it. Another value is left. With KEYS 0, a value with no /
# that does not run on is left (check_escapes). on() follows systemd's
# parser (env-file.c) through a value: a quote opens only at the value's
# start or after a closed quote, blanks between (else it is kept as it
# is), a \ takes the next character, in double quotes too, and nothing
# escapes in single quotes. The value runs on when it ends in a quote left
# open or in a \ (also one before blanks or a \r, which systemd does not
# run on with: that errs on the side of stopping).
odd_lines() {
	awk -v q="'" -v keys="$1" '
	function on(v, j, ch, st) {
		st = "pre"
		for (j = 1; j <= length(v); j++) {
			ch = substr(v, j, 1)
			if (st == "single") { if (ch == q) st = "pre" }
			else if (st == "double") { if (ch == "\"") st = "pre"; else if (ch == "\\") st = "double-escape" }
			else if (st == "double-escape") st = "double"
			else if (st == "escape") st = "value"
			else if (ch == "\\") st = "escape"
			else if (st == "value") continue
			else if (ch == q) st = "single"
			else if (ch == "\"") st = "double"
			else if (ch != " " && ch != "\t") st = "value"
		}
		return st != "pre" && st != "value"
	}
	{
		l = $0
		sub(/^[ \t]+/, "", l)
		r = index(l, "\r")
		if (r > 0 && r < length(l)) bad = 1
		else if (l ~ /^[#;]/) bad = (l ~ /\\\r?$/)
		else if ((i = index(substr(l, 2), "=")) == 0) bad = 0
		else {
			v = substr(l, i + 2)
			sub(/^[ \t]+/, "", v)
			sub(/[ \t\r]+$/, "", v)
			c = substr(v, 1, 1)
			in2 = substr(v, 2, length(v) - 2)
			if (c == q) bad = length(v) < 2 || substr(v, length(v)) != q || index(in2, q) > 0
			else if (c == "\"") bad = length(v) < 2 || substr(v, length(v)) != c || index(in2, c) > 0 || index(in2, "\\") > 0
			else bad = index(v, "\\") > 0
			if (bad && keys && !on(v)) {
				k = substr(l, 1, i)
				sub(/[ \t]+$/, "", k)
				bad = k ~ /^QUEUE_GOBLIN_([A-Z0-9_]+_(API_KEY|PASSWORD|TOKEN)|MASTER_KEY)_FILE$/
			}
			if (bad && !keys && index(v, "/") == 0 && !on(v)) bad = 0
		}
		if (bad) { printf "%s%d", s, NR; s = ", " }
	}' "$ENVF"
}

# odd_stop LINES WHAT stops on the lines odd_lines gave, if any, naming
# them by number only (a line may hold a key): the script cannot tell WHAT.
odd_stop() {
	local lines=$1
	case $lines in
	"") return 0 ;;
	*,*) lines="lines $lines of $ENVF are" ;;
	*) lines="line $lines of $ENVF is" ;;
	esac
	die "$lines written in a way this script does not read as systemd does (a \\ outside single quotes, a quote that does not wrap the whole value, or a \\r inside the line), so it cannot tell $2. Write the value plainly or in single quotes (they keep a \\ as it is), or remove the line, then run this again."
}

# check_role_lines stops on a line that would make the role checks read a
# key setting otherwise than systemd does (odd_lines 1), with keys as files
# and with credentials alike.
check_role_lines() {
	[ -f "$ENVF" ] || return 0
	odd_stop "$(odd_lines 1)" "which key a setting names"
}

# same_file VALUE FILE: a setting's VALUE names FILE as Queue Goblin opens it. A
# value without a / is a credential's name, not a file; one with a / is a
# path from /, where Queue Goblin runs, and names FILE by its path or by another
# path to it (with //, /./ or .., or by a link). A key setting with a
# relative path stops the script first (check_key_paths), but Queue Goblin still
# reads one in another setting, such as a TLS file's, from /.
same_file() {
	local v=$1
	case $v in
	/*) ;;
	*/*) v=/$v ;;
	*) return 1 ;;
	esac
	[ "$v" = "$2" ] || same_inode "$v" "$2"
}

# same_inode PATH FILE is [ PATH -ef FILE ], which looks PATH up: on a
# network mount that does not answer, that could wait for ever. So with
# timeout there, the lookup gets 10 seconds; a PATH that does not answer
# in time (or cannot be looked up) counts as FILE, so the key file stays,
# the script says so once, and PATH is not looked up again.
slow=$'\n'
same_inode() {
	local rc=0
	case $slow in *$'\n'"$1"$'\n'*) return 0 ;; esac
	if ! command -v timeout >/dev/null; then
		[ "$1" -ef "$2" ]
		return
	fi
	timeout -s KILL 10 test "$1" -ef "$2" || rc=$?
	case $rc in 0 | 1) return "$rc" ;; esac
	slow="$slow$1"$'\n'
	say "A setting in $ENVF names a path that did not answer within 10 seconds (a network mount that is down?), so the key files it might name stay as they are (its value is not shown). Run this again once it answers to move them." >&2
	return 0
}

# The service's credentials folder ($CREDENTIALS_DIRECTORY), where a bare
# credential name is found.
runcreds=/run/credentials/queue-goblin.service/

# key_of VALUE prints what the key setting's VALUE names, so that two can be
# compared: "cred NAME" for a credential, by its bare name or by its path in
# the service's credentials folder, and (with credentials) for a key file of
# that name in $SECRETS, which migrate_secrets makes the credential NAME;
# "file PATH" for any other file, with PATH resolved (canon). A path canon
# cannot resolve is taken as written: Queue Goblin cannot open it either.
key_of() {
	local v=$1 c d alt name
	case $v in
	*/*) ;;
	*)
		printf 'cred %s\n' "$v"
		return 0
		;;
	esac
	c=$(canon "$v") || c=$v
	alt=$(canon "$runcreds") || alt=${runcreds%/}
	for d in "$runcreds" "$alt/"; do
		name=${c#"$d"}
		if [ "$name" != "$c" ] && [ -n "$name" ] && [[ $name != */* ]]; then
			printf 'cred %s\n' "$name"
			return 0
		fi
	done
	if [ "$creds" -eq 1 ] && d=$(canon "$SECRETS"); then
		name=${c#"$d"/}
		if [ "$name" != "$c" ] && valid_name "$name"; then
			printf 'cred %s\n' "$name"
			return 0
		fi
	fi
	printf 'file %s\n' "$c"
}

# key_file REF prints the file key_of's REF stands for, if any: the file
# itself, or with credentials the plain key file a credential is made from.
key_file() {
	case $1 in
	"file "*) printf '%s' "${1#file }" ;;
	"cred "*) [ "$creds" -eq 0 ] || printf '%s' "$SECRETS/${1#cred }" ;;
	esac
}

# one_key A B: the key settings' values A and B name one key (key_of), or
# one file by two names (a hard link: same_file's -ef).
one_key() {
	local a b
	a=$(key_of "$1")
	b=$(key_of "$2")
	[ "$a" != "$b" ] || return 0
	a=$(key_file "$a")
	b=$(key_file "$b")
	[ -n "$a" ] && [ -n "$b" ] && [ "$a" -ef "$b" ]
}

# master_named VALUE: the key setting's VALUE names Queue Goblin's master key, the
# one QUEUE_GOBLIN_MASTER_KEY_FILE names (it prints "own") or the one this script
# keeps, which Queue Goblin uses without that setting (it prints "kept").
master_named() {
	local own
	own=$(get_setting QUEUE_GOBLIN_MASTER_KEY_FILE)
	if [ -n "$own" ] && one_key "$own" "$1"; then
		echo own
	elif one_key "$(key_ref master_key)" "$1"; then
		echo kept
	else
		return 1
	fi
}

# fresh_name SETTING VALUE prints the name the script gives SETTING's key,
# or NAME when that name is not one, or would name VALUE's key or the
# master key again.
fresh_name() {
	local want
	want=$(setting_key "$1")
	if ! valid_name "$want" || one_key "$(key_ref "$want")" "$2" || master_named "$(key_ref "$want")" >/dev/null; then
		want=NAME
	fi
	printf '%s' "$want"
}

# check_roles stops when one key would serve two roles. The master key
# opens every setting saved in the web UI, and the read token goes to every
# scraper: so the read token's setting never names the master key (the one
# QUEUE_GOBLIN_MASTER_KEY_FILE names, or the one this script keeps) or an app's
# key, and no app's key setting (nor the alert token's) names the master
# key. A setting names a key by any spelling (key_of, one_key): a bare
# credential name or its path in the credentials folder, //, /./, .., a
# link, a hard link, or a file not made yet (the master key on a first
# install). Two app settings that name one key are left alone. It reads the
# settings as systemd does, the last line of each, once no line is written
# in a way it would read otherwise (check_role_lines), and names only the
# settings: a value may be a key pasted there. Queue Goblin refuses a key in two
# roles at start too, and also compares what the keys hold.
check_roles() {
	local line setting value token whose want
	[ -f "$ENVF" ] || return 0
	check_role_lines
	token=$(get_setting QUEUE_GOBLIN_READ_TOKEN_FILE)
	if [ -n "$token" ] && whose=$(master_named "$token"); then
		want=$(fresh_name QUEUE_GOBLIN_READ_TOKEN_FILE "$token")
		if [ "$whose" = own ]; then
			setting="QUEUE_GOBLIN_READ_TOKEN_FILE and QUEUE_GOBLIN_MASTER_KEY_FILE in $ENVF name the same key (their values are not shown)."
		else
			setting="QUEUE_GOBLIN_READ_TOKEN_FILE in $ENVF names Queue Goblin's master key (its value is not shown)."
		fi
		die "$setting Every scraper holds the read token, so it must be a key of its own: store one with: sudo $self --add-key $want (it asks for the key), set QUEUE_GOBLIN_READ_TOKEN_FILE=$(key_ref "$want") in $ENVF, then run this again."
	fi
	# Split at the first = only: read with IFS== drops a trailing = (a
	# value may end in one), which get_setting keeps.
	while IFS= read -r line; do
		setting=${line%%=*} value=${line#*=}
		[ -n "$value" ] && [ "$setting" != QUEUE_GOBLIN_READ_TOKEN_FILE ] || continue
		if whose=$(master_named "$value"); then
			want=$(fresh_name "$setting" "$value")
			if [ "$whose" = own ]; then
				whose="$setting and QUEUE_GOBLIN_MASTER_KEY_FILE in $ENVF name the same key (their values are not shown), but the master key"
			else
				whose="$setting in $ENVF names Queue Goblin's master key (its value is not shown), which"
			fi
			die "$whose must never be an app's key, password or token. Store the app's own with: sudo $self --add-key $want (it asks for the key), set $setting=$(key_ref "$want") in $ENVF, then run this again."
		fi
		if [ -n "$token" ] && one_key "$token" "$value"; then
			want=$(fresh_name QUEUE_GOBLIN_READ_TOKEN_FILE "$token")
			die "QUEUE_GOBLIN_READ_TOKEN_FILE and $setting in $ENVF name the same key (their values are not shown). Every scraper holds the read token, so it must never be an app's key, password or token: store a token of its own with: sudo $self --add-key $want (it asks for the key), set QUEUE_GOBLIN_READ_TOKEN_FILE=$(key_ref "$want") in $ENVF, then run this again."
		fi
	done < <(last_settings | grep -E '^QUEUE_GOBLIN_[A-Z0-9_]+_(API_KEY|PASSWORD|TOKEN)_FILE=' || true)
}

# app_key_free NAME APP stops before the questions on a terminal store
# APP's key as the key NAME, when the master key's or the read token's
# setting names that key (--add-key checks the master key alike).
app_key_free() {
	local token
	token=$(get_setting QUEUE_GOBLIN_READ_TOKEN_FILE)
	if [ "$(master_named "$(key_ref "$1")" || true)" = own ]; then
		die "QUEUE_GOBLIN_MASTER_KEY_FILE in $ENVF names the key $1, where this script would store $2's key, so Queue Goblin's master key would be replaced, and every setting saved in the web UI lost with it. Point QUEUE_GOBLIN_MASTER_KEY_FILE at the master key's own file, then run this again; $2's key was not stored."
	fi
	if [ -n "$token" ] && one_key "$token" "$(key_ref "$1")"; then
		die "QUEUE_GOBLIN_READ_TOKEN_FILE in $ENVF names the key $1, where this script would store $2's key, so every scraper would hold it. Point QUEUE_GOBLIN_READ_TOKEN_FILE at a token of its own, then run this again; $2's key was not stored."
	fi
}

# names FILE sets refs to the number of settings that name FILE
# (same_file). It runs in the script's own shell, so same_inode keeps the
# paths that did not answer from one file to the next.
names() {
	local v
	refs=0
	while IFS= read -r v; do
		if same_file "${v#*=}" "$1"; then refs=$((refs + 1)); fi
	done < <(settings)
}

# point_at OLD NEW changes every key setting whose value is OLD to NEW.
point_at() {
	awk -v old="$1" -v new="$2" '
		/^QUEUE_GOBLIN_[A-Z0-9_]+_(API_KEY|PASSWORD|TOKEN)_FILE=/ {
			i = index($0, "=")
			if (substr($0, i + 1) == old) $0 = substr($0, 1, i) new
		}
		{ print }' "$ENVF" >"$tmp/env"
	cat "$tmp/env" >"$ENVF"
}

key_exists() {
	if [ "$creds" -eq 1 ]; then [ -e "$CREDS/$1.cred" ]; else [ -e "$SECRETS/$1" ]; fi
}

# key_ref NAME is what a _FILE setting says to use the key NAME: the bare
# name for a credential (Queue Goblin finds it in $CREDENTIALS_DIRECTORY), or the
# file's path.
key_ref() {
	if [ "$creds" -eq 1 ]; then printf '%s' "$1"; else printf '%s' "$SECRETS/$1"; fi
}

# seal_key NAME encrypts standard input into $CREDS/.NAME.new (mode 0600)
# and checks that it decrypts. The value goes from the pipe straight into
# systemd-creds (its default key, auto: the TPM2 and the host key when there
# is a TPM, else the host key), so it never reaches the disk in clear. On
# failure it removes that file and returns 1.
seal_key() {
	local new=$CREDS/.$1.new
	rm -f "$new"
	if systemd-creds encrypt --name="$1" - "$new" &&
		systemd-creds decrypt --name="$1" "$new" - >/dev/null 2>&1 &&
		chmod 0600 "$new"; then
		return 0
	fi
	rm -f "$new"
	return 1
}

# store_key NAME stores standard input as the key NAME: an encrypted
# credential (seal_key), or a file only root and Queue Goblin can read. Either way
# the new file replaces the old one only once it is complete.
store_key() {
	local name=$1
	if [ "$creds" -eq 1 ]; then
		seal_key "$name" || die "systemd-creds cannot encrypt the key $name, or cannot decrypt it again"
		mv -f "$CREDS/.$name.new" "$CREDS/$name.cred"
	else
		cat >"$SECRETS/.$name.new"
		chown root:queue-goblin "$SECRETS/.$name.new"
		chmod 0640 "$SECRETS/.$name.new"
		mv -f "$SECRETS/.$name.new" "$SECRETS/$name"
	fi
}

# same_key NAME FILE: the credential NAME holds what FILE holds (line ends
# aside). The keys go through shell variables only.
same_key() {
	local a b
	a=$(systemd-creds decrypt --name="$1" "$CREDS/$1.cred" - 2>/dev/null) || return 1
	b=$(cat "$2") || return 1
	[ "$a" = "$b" ]
}

# migrate_secrets turns the key files an earlier install.sh (or an older
# systemd) left in /etc/queue-goblin/secrets into encrypted credentials. It
# touches only the master key, unless QUEUE_GOBLIN_MASTER_KEY_FILE names it (as
# systemd reads the settings, by any path to it: then it is the admin's
# own), and files that no setting names (same_file) but plainly written
# key settings (the lines point_at changes); other files, such as one a
# quoted or a TLS setting names, stay as they are. Such a file with no credential of its name is moved if it is
# the master key or a key setting names it, unless its name looks like a
# key itself (an earlier --add-key took any name): a credential's name is
# in the drop-in, which every user can read. One beside a credential that
# holds the same key (left by a run that stopped part way, or copied
# there) is removed, and the script says so; one beside a credential that
# holds another key stays, and the script names both. Every key is
# encrypted first, and when one cannot be, no file is moved. Then the
# credentials take their places, the drop-in is written again and systemd
# loads it, the settings are pointed at the credentials, and only then are
# the files removed (unlinked). A run that stops part way so leaves a
# drop-in and settings that name keys that exist, and says which files it
# left beside their credentials.
migrate_secrets() {
	local f name refs keyrefs sealed="" left="" n count=0
	[ -d "$SECRETS" ] || return 0
	for f in "$SECRETS"/*; do
		[ -f "$f" ] && [ ! -L "$f" ] || continue
		name=${f##*/}
		valid_name "$name" || continue
		keyrefs=0
		if [ "$name" = master_key ]; then
			! same_file "$(get_setting QUEUE_GOBLIN_MASTER_KEY_FILE)" "$f" || continue
		else
			names "$f"
			keyrefs=$(grep -Ec "^QUEUE_GOBLIN_[A-Z0-9_]+_(API_KEY|PASSWORD|TOKEN)_FILE=$f\$" "$ENVF" || true)
			[ "$keyrefs" -eq "$refs" ] || continue
		fi
		if key_exists "$name"; then
			if same_key "$name" "$f"; then
				left="$left $name"
			else
				say "$f and $CREDS/$name.cred hold different keys, so both stay. Queue Goblin uses the file only while a setting in $ENVF names it. Remove the one you do not need; to remove the file, first point any setting that names the file at $name." >&2
			fi
			continue
		fi
		[ "$name" = master_key ] || [ "$keyrefs" -gt 0 ] || continue
		# A credential's name is in the drop-in, which every user can read.
		if key_like "$name"; then
			say "A key file in $SECRETS has a name that looks like a key itself, so it stays a file (its name is not shown). Store that key with: sudo $self --add-key NAME, set the setting that names the file to NAME, then remove the file." >&2
			continue
		fi
		if ! seal_key "$name" <"$f"; then
			for n in $sealed; do rm -f "$CREDS/.$n.new"; done
			die "systemd-creds cannot encrypt the key $name, or cannot decrypt it again, so no key file was moved; $SECRETS is as it was"
		fi
		sealed="$sealed $name"
		count=$((count + 1))
	done
	if [ -n "$sealed$left" ]; then
		moving=$left
		for n in $sealed; do
			mv -f "$CREDS/.$n.new" "$CREDS/$n.cred"
			moving="$moving $n"
		done
		write_dropin
		systemctl daemon-reload
		for n in $moving; do
			[ "$n" = master_key ] || point_at "$SECRETS/$n" "$n"
		done
		# The same order as in $moving, which so names only the files left.
		for n in $moving; do
			rm -f "$SECRETS/$n"
			moving=${moving#" $n"}
		done
		[ "$count" -eq 0 ] || say "Moved $count key file(s) from $SECRETS into encrypted credentials in $CREDS."
		[ -z "$left" ] || say "Removed the key file(s)$left from $SECRETS: their encrypted credentials in $CREDS hold the same keys."
	fi
	rmdir "$SECRETS" 2>/dev/null || true
}

# check_creds stops when a credential no longer decrypts here, since the
# service would not start: a TPM-sealed one is bound to PCR 7 (systemd-creds'
# default), which a Secure Boot or firmware key update changes. The key
# --add-key is about to replace is not checked.
check_creds() {
	local f name bad=""
	for f in "$CREDS"/*.cred; do
		[ -f "$f" ] || continue
		name=${f##*/}
		name=${name%.cred}
		[ "$name" != "$keyname" ] || continue
		systemd-creds decrypt --name="$name" "$f" - >/dev/null 2>&1 || bad="$bad $name"
	done
	[ -n "$bad" ] || return 0
	say "These keys no longer decrypt on this machine:$bad" >&2
	say "(after a Secure Boot or firmware update, or copied from another machine)." >&2
	if [ "$bad" != " master_key" ]; then
		say "Store each again with: sudo $self --add-key NAME" >&2
	fi
	case " $bad " in
	*" master_key "*)
		say "The master key cannot be stored again: the settings saved in the web UI" >&2
		say "are lost with it. Move $DATA/settings.json aside and remove $CREDS/master_key.cred," >&2
		say "then run this again to make a new key, and add those settings again." >&2
		;;
	esac
	exit 1
}

# saved_settings: settings saved in the web UI are here, sealed with the
# master key Queue Goblin used.
saved_settings() { [ -e "$DATA/settings.json" ] || [ -L "$DATA/settings.json" ]; }

# own_master_key: QUEUE_GOBLIN_MASTER_KEY_FILE in the settings file, read as
# systemd reads it, names a master key of the admin's own, which Queue Goblin
# uses in place of the script's (the settings file wins over the drop-in).
# One naming the script's own key is not: by its name, or by its file (with
# keys as files) or the full path the drop-in's %d/master_key stands for
# (with credentials), by any path to it (canon: //, /./, .. or a link; the
# key may be gone, which canon allows).
own_master_key() {
	local v
	[ -f "$ENVF" ] || return 1
	v=$(get_setting QUEUE_GOBLIN_MASTER_KEY_FILE)
	[ -n "$v" ] && [ "$v" != "$(key_ref master_key)" ] || return 1
	case $v in /*) v=$(canon "$v") || return 0 ;; *) return 0 ;; esac
	if [ "$creds" -eq 1 ]; then
		[ "$v" != "$(canon "${runcreds}master_key")" ]
	else
		[ "$v" != "$(canon "$SECRETS/master_key")" ]
	fi
}

# own_key_there: the file the admin's own QUEUE_GOBLIN_MASTER_KEY_FILE names is
# there. Queue Goblin makes a new key in place of a file that is not, so the
# saved settings would no longer open. A bare name, or a path in
# /run/credentials/ (by any spelling, canon), is a credential: a drop-in
# of the admin's own may load it, Queue Goblin never makes one there, and the
# folder is there only while the service runs, so those pass.
own_key_there() {
	local v c
	v=$(get_setting QUEUE_GOBLIN_MASTER_KEY_FILE)
	case $v in /*) ;; *) return 0 ;; esac
	c=$(canon "$v") || c=$v
	case $c in /run/credentials/*) return 0 ;; esac
	[ -e "$v" ]
}

# check_master_key stops when the master key is gone (no credential, and no
# key file that becomes one) but the settings saved in the web UI are here:
# they were sealed with it, and a new key would make them unreadable with no
# word but a line in Queue Goblin's log. With the admin's own master key in use,
# it stops only when the file that setting names is gone (own_key_there),
# and prepare_keys makes no key while saved settings are here.
check_master_key() {
	local where=$SECRETS/master_key
	saved_settings || return 0
	if own_master_key; then
		own_key_there ||
			die "QUEUE_GOBLIN_MASTER_KEY_FILE in $ENVF names your own master key, but its file is not there (its value is not shown), and $DATA/settings.json was sealed with that key: Queue Goblin would make a new key in its place, and every setting saved in the web UI would be lost with it. Put your key back where that setting says, or move settings.json aside to start again; then run this again."
		return 0
	fi
	if key_exists master_key; then return 0; fi
	if [ "$creds" -eq 1 ]; then
		[ ! -f "$SECRETS/master_key" ] || [ -L "$SECRETS/master_key" ] || return 0
		where="$CREDS/master_key.cred, or a plain copy of it as $SECRETS/master_key, owned by root with mode 0600 (the script encrypts it)"
	fi
	die "the master key is gone, but $DATA/settings.json was sealed with it, so a new key would lose every setting saved in the web UI. Put the key back as $where, or move settings.json aside to start again; then run this again."
}

# check_kept_keys stops when a key setting names a key this script keeps (a
# bare credential name, or a file in /etc/queue-goblin/secrets, as --add-key
# stores them; the read token too) and that key is not here: Queue Goblin would
# not start, and the script would find out only after it had replaced the
# program and restarted the service. It says how to put the key back. A
# value not in the form of the names the script makes may be a key pasted
# there, so it names only the setting then, and the name the script gives
# that setting's key. A bare name may be loaded by a drop-in of the admin's
# own (LoadCredential= and the like): the advice then names the full path
# such a key has, which this check skips, as every other file a setting
# names: those are the admin's own. It reads the settings as systemd does
# (last_settings), so a quoted or indented one is checked too, and a line
# a later one of the same setting overrides is not.
check_kept_keys() {
	local setting value name want hint
	[ -f "$ENVF" ] || return 0
	while IFS='=' read -r setting value; do
		name=${value#"$SECRETS"/}
		valid_name "$name" || continue
		if [ "$value" = "$name" ]; then
			if [ "$creds" -eq 1 ] && [ -f "$CREDS/$name.cred" ]; then continue; fi
		elif [ -f "$value" ]; then
			continue
		fi
		if ! made_name "$name"; then
			want=$(setting_key "$setting")
			valid_name "$want" || want=NAME
			hint=""
			[ "$value" != "$name" ] || hint=" If a drop-in of your own loads it (LoadCredential= or the like), put /run/credentials/queue-goblin.service/ before the name in that line instead."
			die "$setting in $ENVF names a key that is not here, so Queue Goblin would not start (its value is not shown, in case it is the key itself). Store the key with: sudo $self --add-key $want (it asks for the key), and set $setting=$(key_ref "$want") in $ENVF (or remove that line), then run this again.$hint"
		fi
		hint=""
		[ "$value" != "$name" ] || hint=" If a drop-in of your own loads it (LoadCredential= or the like), set $setting=/run/credentials/queue-goblin.service/$name instead."
		want=$(key_ref "$name")
		if key_exists "$name"; then
			die "$setting=$value in $ENVF names a key that is not here, so Queue Goblin would not start. Set $setting=$want in $ENVF, then run this again.$hint"
		elif [ "$value" = "$want" ]; then
			die "$setting=$value in $ENVF names a key that is not here, so Queue Goblin would not start. Store it with: sudo $self --add-key $name (or remove that line), then run this again.$hint"
		fi
		die "$setting=$value in $ENVF names a key that is not here, so Queue Goblin would not start. Store it with: sudo $self --add-key $name, and set $setting=$want in $ENVF (or remove that line), then run this again.$hint"
	done < <(last_settings | grep -E '^QUEUE_GOBLIN_[A-Z0-9_]+_(API_KEY|PASSWORD|TOKEN)_FILE=' || true)
}

# check_key_paths stops when a key setting (an app's, the read token's or
# the master key's) holds a path with a / that does not start with one.
# Queue Goblin refuses such a path, so a key pasted there is never taken for a
# file (the service runs from /, where an earlier Queue Goblin read it), and an
# upgrade would otherwise replace the program and restart the service
# before Queue Goblin stopped on it (or, for the master key, left the settings
# saved in the web UI shut). It reads the settings as systemd does
# (last_settings: a line a later one overrides is not checked) and names
# only the setting: its value may be the key itself.
check_key_paths() {
	local setting value
	[ -f "$ENVF" ] || return 0
	while IFS='=' read -r setting value; do
		case $value in
		/*) ;;
		. | .. | */*) die "$setting in $ENVF holds a relative path, which Queue Goblin refuses (its value is not shown, in case it is the key itself). Set it to the key file's full path, from /, then run this again." ;;
		esac
	done < <(last_settings | grep -E '^QUEUE_GOBLIN_([A-Z0-9_]+_(API_KEY|PASSWORD|TOKEN)|MASTER_KEY)_FILE=' || true)
}

# prepare_keys makes the place for keys, moves plain key files into
# credentials where systemd can decrypt them, and makes the master key.
prepare_keys() {
	if [ "$creds" -eq 1 ]; then
		install -d -m 0700 -o root -g root "$CREDS"
		check_creds
		migrate_secrets
	else
		install -d -m 0750 -o root -g queue-goblin "$SECRETS"
	fi
	# The master key encrypts every setting saved in the web UI. Never make
	# a new one while one exists, or while settings sealed with a lost one
	# are here: every saved setting would be lost with it. With the admin's
	# own master key in use, saved settings were sealed with that one, and a
	# new key here would only be used, and open nothing, once that setting
	# was removed: so then none is made either.
	if ! key_exists master_key; then
		check_master_key
		if ! own_master_key || ! saved_settings; then
			head -c 32 /dev/urandom | base64 | store_key master_key
		fi
	fi
}

# write_dropin hands every key to the service: a LoadCredentialEncrypted
# line per credential, and where the master key is. It is written again on
# every run, so it always matches the keys there are.
write_dropin() {
	local f name
	install -d -m 0755 -o root -g root "$DROPINS"
	{
		say "# Written by install.sh on every run; changes here are lost."
		if [ "$creds" -eq 1 ]; then
			say "# The keys systemd decrypts at start and hands to Queue Goblin alone."
			say "[Service]"
			for f in "$CREDS"/*.cred; do
				[ -f "$f" ] || continue
				name=${f##*/}
				name=${name%.cred}
				valid_name "$name" || continue
				say "LoadCredentialEncrypted=$name:$f"
			done
			say "Environment=QUEUE_GOBLIN_MASTER_KEY_FILE=%d/master_key"
			# systemd 253 (and later 251 and 252 stable releases) lets a
			# service with encrypted credentials reach the TPM by itself;
			# before, the device policy PrivateDevices=yes sets blocks it.
			if [ "$sdver" -lt 253 ] && [ -e /dev/tpmrm0 ]; then
				say "DeviceAllow=/dev/tpmrm0 rw"
			fi
		else
			say "# Where Queue Goblin's master key is."
			say "[Service]"
			say "Environment=QUEUE_GOBLIN_MASTER_KEY_FILE=$SECRETS/master_key"
		fi
	} >"$tmp/dropin"
	install -m 0644 -o root -g root "$tmp/dropin" "$DROPIN"
}

# key_hint NAME guesses the setting that names the key NAME.
key_hint() {
	local app suffix
	case $1 in
	*_key) app=${1%_key} suffix=API_KEY ;;
	*_password) app=${1%_password} suffix=PASSWORD ;;
	*_pass) app=${1%_pass} suffix=PASSWORD ;;
	*_token) app=${1%_token} suffix=TOKEN ;;
	*) app="<app>" suffix=API_KEY ;;
	esac
	printf 'QUEUE_GOBLIN_%s_%s_FILE' "$(printf '%s' "$app" | tr '[:lower:]' '[:upper:]')" "$suffix"
}

# setting_key SETTING is the name the script gives the key a key setting
# names, as in queue-goblin.env's examples: sonarr_key for
# QUEUE_GOBLIN_SONARR_API_KEY_FILE, nzbget_pass for QUEUE_GOBLIN_NZBGET_PASSWORD_FILE,
# plex_token for QUEUE_GOBLIN_PLEX_TOKEN_FILE.
setting_key() {
	local app=${1#QUEUE_GOBLIN_}
	app=${app%_FILE}
	case $app in
	*_API_KEY) app=${app%_API_KEY}_key ;;
	*_PASSWORD) app=${app%_PASSWORD}_pass ;;
	*_TOKEN) app=${app%_TOKEN}_token ;;
	esac
	printf '%s' "$app" | tr '[:upper:]' '[:lower:]'
}

# The account and group databases, with or without getent.
passwd_db() { getent passwd 2>/dev/null || cat /etc/passwd; }
group_db() { getent group 2>/dev/null || cat /etc/group; }
queue_goblin_entry() { getent passwd queue-goblin 2>/dev/null || awk -F: '$1 == "queue-goblin"' /etc/passwd; }

# check_existing_account accepts a queue-goblin account that is already there only
# if it is a system account with no login shell: whoever could log in as it
# could read Queue Goblin's data and keys.
check_existing_account() {
	local entry uid shell sysmax
	entry=$(queue_goblin_entry)
	uid=$(printf '%s' "$entry" | cut -d: -f3)
	shell=$(printf '%s' "$entry" | cut -d: -f7)
	sysmax=$(awk '$1 == "SYS_UID_MAX" { print $2 }' /etc/login.defs 2>/dev/null || true)
	case $sysmax in "" | *[!0-9]*) sysmax=999 ;; esac
	case $uid in "" | *[!0-9]*) die "cannot read the queue-goblin account; remove it, then run this again" ;; esac
	if [ "$uid" -eq 0 ] || [ "$uid" -gt "$sysmax" ]; then
		die "an account named queue-goblin exists and is not a system account (user ID $uid); remove it or rename it, then run this again"
	fi
	case $shell in
	*/nologin | */false) ;;
	*) die "the queue-goblin account has a login shell (${shell:-/bin/sh}); Queue Goblin's account must have none. Set its shell to $nologin or remove it, then run this again" ;;
	esac
}

# check_account_ids accepts the queue-goblin account, new or existing, only if it
# shares its IDs with no one: its group is queue-goblin, no other group has that
# group's ID, no other account is in the group or has it as its primary
# group, and no other account has its user ID. The group can read the
# settings (and, with an older systemd, the keys), and an account with
# Queue Goblin's user ID is Queue Goblin.
check_account_ids() {
	local entry uid gid others
	entry=$(queue_goblin_entry)
	uid=$(printf '%s' "$entry" | cut -d: -f3)
	gid=$(printf '%s' "$entry" | cut -d: -f4)
	case $uid:$gid in *[!0-9:]* | :* | *:) die "cannot read the queue-goblin account; remove it, then run this again" ;; esac
	[ "$(id -gn queue-goblin 2>/dev/null || true)" = queue-goblin ] ||
		die "the queue-goblin account's group is not queue-goblin; remove the account, then run this again"
	others=$(group_db | awk -F: -v g="$gid" '$3 == g && $1 != "queue-goblin" { printf "%s%s", s, $1; s = "," }')
	[ -z "$others" ] ||
		die "other groups have the queue-goblin group's ID $gid ($others), so their members could read Queue Goblin's settings and keys; remove them or give them another ID, then run this again"
	others=$(group_db | awk -F: -v g="$gid" '$3 == g {
		n = split($4, m, ",")
		for (i = 1; i <= n; i++) if (m[i] != "" && m[i] != "queue-goblin") { printf "%s%s", s, m[i]; s = "," }
	}')
	[ -z "$others" ] ||
		die "the queue-goblin group has other members ($others), who could read Queue Goblin's settings and keys; take them out of it, then run this again"
	others=$(passwd_db | awk -F: -v g="$gid" '$4 == g && $1 != "queue-goblin" { printf "%s%s", s, $1; s = "," }')
	[ -z "$others" ] ||
		die "other accounts have the queue-goblin group as their primary group ($others), so they could read Queue Goblin's settings and keys; give them another group, then run this again"
	others=$(passwd_db | awk -F: -v u="$uid" '$3 == u && $1 != "queue-goblin" { printf "%s%s", s, $1; s = "," }')
	[ -z "$others" ] ||
		die "other accounts have the queue-goblin account's user ID $uid ($others), so they are Queue Goblin; remove them or give them another ID, then run this again"
}

# as_queue-goblin runs a command as Queue Goblin's own user (runuser, or setpriv where
# runuser is missing), so what it writes is that user's and no chown
# follows that a planted link could redirect. Without either it returns
# 127, as for a missing command: trying again cannot help.
as_queue-goblin() {
	if command -v runuser >/dev/null 2>&1; then
		runuser -u queue-goblin -g queue-goblin -G queue-goblin -- "$@"
	elif command -v setpriv >/dev/null 2>&1; then
		setpriv --reuid=queue-goblin --regid=queue-goblin --clear-groups --no-new-privs "$@"
	else
		say "Neither runuser nor setpriv is here to run the program as the queue-goblin user." >&2
		return 127
	fi
}

# Refuse before an install probe or a restore changes the live installation.
check_privilege_tool() {
	if ! command -v runuser >/dev/null 2>&1 && ! command -v setpriv >/dev/null 2>&1; then
		die "Neither runuser nor setpriv is here to run the program as the queue-goblin user; install util-linux and run this again. The program was not run."
	fi
}

# A candidate's read-only probes get no inherited installer environment.
# A shell separates the executable from env's NAME=value parsing even when
# TMPDIR holds an equals sign. The program and staging folder stay root-owned.
probe_queue_goblin() {
	# shellcheck disable=SC2016 # The child shell expands its own arguments.
	as_queue-goblin env -i PATH=/usr/bin:/bin HOME="$DATA" \
		QUEUE_GOBLIN_LISTEN="${probe_listen:-}" QUEUE_GOBLIN_TLS_CERT_FILE="${probe_tls:-}" \
		/bin/sh -c 'exec "$0" "$@"' "$@"
}

# service_up waits up to 20 seconds for Queue Goblin to answer its health
# check, where the settings say it listens.
service_up() {
	local probe_listen probe_tls
	probe_listen=$(get_setting QUEUE_GOBLIN_LISTEN)
	probe_listen=${probe_listen:-:8484}
	probe_tls=$(get_setting QUEUE_GOBLIN_TLS_CERT_FILE)
	for _ in $(seq 1 20); do
		if probe_queue_goblin "$BIN" healthcheck >/dev/null 2>&1; then
			return 0
		fi
		sleep 1
	done
	return 1
}

# --- restore a snapshot ---------------------------------------------------------

# A restore keeps its record in $SNAPS/.restore (root's, 0600), outside
# the folders it swaps: the snapshot it puts back, then a line for each
# step once its copy is staged (staged=STEP) and once it is done
# (done=STEP). A run cut short is finished by running the same restore
# again: each step done is skipped, and a step is never begun again once
# what it replaces has moved aside.
restore_done() { grep -qxF -- "$1" "$SNAPS/.restore"; }
restore_mark() { printf '%s\n' "$1" >>"$SNAPS/.restore"; }

# restore_tree STEP LIVE SRC CARRY [MODE OWNER] replaces the folder LIVE
# with a copy of SRC, keeping LIVE's entries named in CARRY (paths below
# it, moved across, never copied) and the folder it replaced as
# LIVE.pre-restore. The copy is made beside LIVE (LIVE.restore-new, one
# file system: refused otherwise before anything starts). A SRC that is
# not there (the snapshot has none) moves LIVE aside and puts nothing in
# its place. Until the copy is staged, a rerun moves the CARRY entries
# back and makes it afresh; once it is, the rerun only finishes the swap.
restore_tree() {
	local step=$1 live=$2 src=$3 carry=$4 mode=${5:-} owner=${6:-} staged=$2.restore-new old=$2.pre-restore c
	if restore_done "done=$step"; then return 0; fi
	if ! restore_done "staged=$step"; then
		if [ -e "$staged" ] || [ -L "$staged" ]; then
			for c in $carry; do
				if [ -d "$live" ] && { [ -e "$staged/$c" ] || [ -L "$staged/$c" ]; } && [ ! -e "$live/$c" ] && [ ! -L "$live/$c" ]; then
					mv -- "$staged/$c" "$live/$c" || return 1
				fi
			done
			rm -rf -- "$staged" || return 1
		fi
		if [ -e "$src" ]; then
			cp -a -- "$src" "$staged" || return 1
			if [ -n "$mode" ]; then chmod "$mode" "$staged" || return 1; fi
			if [ -n "$owner" ]; then chown "$owner" "$staged" || return 1; fi
			for c in $carry; do
				if [ -e "$live/$c" ] || [ -L "$live/$c" ]; then
					rm -rf -- "${staged:?}/$c" || return 1
					case $c in */*) [ -d "$staged/${c%/*}" ] || install -d -m 0700 -o root -g root "$staged/${c%/*}" || return 1 ;; esac
					mv -- "$live/$c" "$staged/$c" || return 1
				fi
			done
		fi
		restore_mark "staged=$step" || return 1
	fi
	if [ -e "$staged" ] || [ -L "$staged" ] || [ ! -e "$src" ]; then
		if [ -e "$live" ] || [ -L "$live" ]; then
			if [ -e "$old" ] || [ -L "$old" ]; then
				say "Both $live and $old are here, so $live cannot be moved aside." >&2
				return 1
			fi
			mv -- "$live" "$old" || return 1
		fi
		if [ -e "$staged" ] || [ -L "$staged" ]; then mv -- "$staged" "$live" || return 1; fi
	fi
	restore_mark "done=$step"
}

# restore_file STEP SRC DEST replaces the file DEST with a copy of SRC,
# whole; when the snapshot has no SRC, DEST goes.
restore_file() {
	if restore_done "done=$1"; then return 0; fi
	if [ -e "$2" ]; then
		cp -a -- "$2" "$3.restore-new" && mv -f -- "$3.restore-new" "$3" || return 1
	else
		rm -f -- "$3" || return 1
	fi
	restore_mark "done=$1"
}

# restore_snapshot TIME puts back the snapshot taken at TIME: the data
# folder, the settings folder (key files kept in clear stay as they are:
# they are never in a snapshot), the unit, the drop-in and the program;
# then it starts Queue Goblin if it was running when the snapshot was taken.
# It refuses, before anything is stopped or changed, a snapshot folder
# that is not root's own (0700), a *.pre-restore an earlier restore kept
# (this one would need its place), and another snapshot while a restore is
# cut short (run that one again first).
restore_snapshot() {
	local ts=$1 matches=() d snap name layout keys kept need=0 kb avail p en ac rec=$SNAPS/.restore resume=0 r su qu what
	if ! [[ $ts =~ ^[0-9]{8}T[0-9]{6}Z$ ]]; then
		die "--restore takes a snapshot's time, like 20261124T120000Z; nothing was changed. $(snapshot_list)"
	fi
	# Only the mode letters of ls -ld are read (no find -perm on every system).
	# shellcheck disable=SC2012
	if [ -L "$SNAPS" ] || [ ! -d "$SNAPS" ] || [ ! -O "$SNAPS" ] || [ "$(ls -ld -- "$SNAPS" | cut -c1-10)" != drwx------ ]; then
		die "$SNAPS is not a folder only root can open (owned by root, mode 0700), so its snapshots cannot be trusted; nothing was changed"
	fi
	for d in "$SNAPS/$ts"-*; do
		if [ -d "$d" ] && [ ! -L "$d" ]; then matches+=("$d"); fi
	done
	[ "${#matches[@]}" -eq 1 ] || die "there is no snapshot taken at $ts; nothing was changed. $(snapshot_list)"
	snap=${matches[0]}
	name=${snap##*/}
	[ -O "$snap" ] || die "the snapshot $name is not owned by root, so it cannot be trusted; nothing was changed"
	[ -f "$snap/MANIFEST" ] || die "the snapshot $name has no MANIFEST, so it is not complete; nothing was changed"
	if [ -e "$rec" ] || [ -L "$rec" ]; then
		[ -f "$rec" ] && [ ! -L "$rec" ] || die "$rec is not a file; remove it, then run this again; nothing was changed"
		r=$(awk -F= '$1 == "snapshot" { print substr($0, 10); exit }' "$rec")
		if [ "$r" != "$name" ]; then
			die "a restore of the snapshot ${r:-(unknown)} was cut short; run sudo $self --restore ${r%%-*} to finish it first; nothing was changed"
		fi
		resume=1
	fi
	kv() { awk -F= -v k="$1" '$1 == k { sub(/^[^=]*=/, ""); print; exit }' "$snap/MANIFEST"; }
	layout=$(kv layout)
	keys=$(kv keys)
	kept=$(kv kept)
	en=$(kv was_enabled)
	ac=$(kv was_active)
	# rename-compat: begin
	if [ "$layout" = gluarr ]; then
		die "the snapshot $name was taken before the rename from Gluarr; sudo $self --undo-rename puts that layout back (with --force once Queue Goblin changed since); nothing was changed"
	fi
	if rename_pending; then
		die "this machine still has some of Gluarr's layout; run sudo $self first to finish the move, then restore; nothing was changed"
	fi
	# rename-compat: end
	[ "$layout" = queue-goblin ] || die "the snapshot $name names no layout this script knows; nothing was changed"
	id queue-goblin >/dev/null 2>&1 || die "the queue-goblin account is gone: install Queue Goblin first (sudo $self), then restore; nothing was changed"
	nologin=$(command -v nologin || echo /usr/sbin/nologin)
	check_existing_account
	check_account_ids
	check_privilege_tool
	if [ "$keys" = files ] && [ ! -d "$SECRETS" ]; then
		die "the snapshot $name is from when keys were files in $SECRETS, but they were moved into encrypted credentials since, and a snapshot never holds key files: its settings would name keys that are gone; nothing was changed"
	fi
	case $kept in *[!A-Za-z0-9._/@+\ -]* | /* | *..*) die "the snapshot $name's MANIFEST names odd key files; nothing was changed" ;; esac
	if [ -d "$snap/data" ]; then
		su=$(stat -c %u -- "$snap/data") || die "cannot tell who owns the snapshot's data; nothing was changed"
		qu=$(id -u queue-goblin)
		[ "$su" = "$qu" ] ||
			die "the snapshot's data belongs to user ID $su, but the queue-goblin account is user ID $qu now (was it made again?), so Queue Goblin could not read it. Give the account user ID $su again, or copy the data from $snap/data by hand and chown it; nothing was changed"
	fi
	for p in "$DATA" "$ETC" "$DROPINS"; do
		[ -e "$p" ] || continue
		[ -d "$p" ] && [ ! -L "$p" ] || die "$p is not a folder; nothing was changed"
		same_fs "$p" "${p%/*}" ||
			die "$p is a file system of its own (a mount point), so it cannot be swapped whole; restore its files from $snap by hand; nothing was changed"
	done
	if [ "$resume" -eq 0 ]; then
		for p in "$DATA" "$ETC" "$DROPINS"; do
			if [ -e "$p.pre-restore" ] || [ -L "$p.pre-restore" ]; then
				die "$p.pre-restore, which an earlier restore kept (what it replaced), is still here, and this restore would need its place. Move it aside, or remove it once you no longer need it, then run this again; nothing was changed"
			fi
			if [ -e "$p.restore-new" ] || [ -L "$p.restore-new" ]; then
				die "$p.restore-new, left by an earlier restore, is here; look through it, remove it, then run this again; nothing was changed"
			fi
		done
		for p in "$snap/data" "$snap/etc" "$snap/unit" "$snap/dropins" "$snap/bin"; do
			[ -e "$p" ] || continue
			kb=$({ du -sk -- "$p" 2>/dev/null || true; } | awk 'NR == 1 { print $1 }')
			case $kb in "" | *[!0-9]*) die "cannot tell the size of $p; nothing was changed" ;; esac
			need=$((need + kb))
		done
		need=$((need + need / 10 + 10240))
		for p in "$DATA" "$ETC"; do
			avail=$({ df -Pk -- "$(phys "$p")" 2>/dev/null || true; } | awk 'NR == 2 { print $4 }')
			case $avail in "" | *[!0-9]*) die "cannot tell how much space is free beside $p; nothing was changed" ;; esac
			[ "$avail" -ge "$need" ] ||
				die "not enough free space beside $p to restore the snapshot $name (about $((need / 1024 + 1)) MB needed, $((avail / 1024)) MB free). Free some space, then run this again; nothing was changed"
		done
		say "Restoring the snapshot $name (taken before an upgrade, of version $(kv version))."
	else
		say "Finishing the restore of the snapshot $name, which was cut short."
	fi
	if [ -e "$UNIT" ]; then
		systemctl stop queue-goblin.service || die "systemctl cannot stop queue-goblin.service; nothing more was changed"
		say "  Stopped Queue Goblin."
	fi
	if [ "$resume" -eq 0 ]; then
		if ! { install -m 0600 -o root -g root /dev/null "$rec" && printf 'snapshot=%s\n' "$name" >>"$rec"; }; then
			rm -f -- "$rec" || true
			die "cannot write the record of the restore in $SNAPS (is the disk full?); nothing was changed, but Queue Goblin was stopped: sudo systemctl start queue-goblin"
		fi
	fi
	what="Run this again to finish; what each folder held is kept as FOLDER.pre-restore once replaced"
	restore_tree data "$DATA" "$snap/data" "" || die "cannot put back $DATA from $snap (is the disk full?). $what"
	restore_tree etc "$ETC" "$snap/etc" "secrets $RENAME_STATE $kept" 0750 root:queue-goblin || die "cannot put back $ETC from $snap (is the disk full?). $what"
	restore_tree dropins "$DROPINS" "$snap/dropins" "" || die "cannot put back $DROPINS from $snap. $what"
	restore_file unit "$snap/unit" "$UNIT" || die "cannot put back $UNIT from $snap. $what"
	restore_file bin "$snap/bin" "$BIN" || die "cannot put back $BIN from $snap. $what"
	rm -f -- "$rec" "$SNAPS/.upgrade-pending" || die "the snapshot is back, but $rec could not be removed; remove it by hand"
	say "  Put back the data, settings, keys, unit and program."
	systemctl daemon-reload
	if [ "$en" = 1 ] && [ -e "$UNIT" ]; then
		systemctl enable queue-goblin.service >/dev/null 2>&1 || die "the snapshot is back, but systemctl cannot enable queue-goblin.service; see why with: sudo systemctl enable queue-goblin"
	fi
	if [ "$ac" = 1 ] && [ -e "$UNIT" ]; then
		systemctl start queue-goblin.service || die "the snapshot is back, but Queue Goblin did not start: systemctl status queue-goblin says why"
		if ! service_up; then
			journalctl -u queue-goblin.service -n 20 --no-pager >&2 || true
			die "the snapshot is back, but Queue Goblin does not answer; the log is above"
		fi
		say "  Queue Goblin is running again."
	else
		say "  Queue Goblin was not running when the snapshot was taken, so it was not started."
	fi
	what=""
	for p in "$DATA" "$ETC" "$DROPINS"; do
		if [ -e "$p.pre-restore" ]; then what="$what $p.pre-restore"; fi
	done
	if [ -n "$what" ]; then
		say "Restored $name. What it replaced is kept as:$what. Remove them once Queue Goblin runs as you want (a later restore needs their place)."
	else
		say "Restored $name."
	fi
}

if [ "$action" = restore ]; then
	restore_snapshot "$restore_ts"
	exit 0
fi

# --- uninstall, purge ------------------------------------------------------------

if [ "$action" = uninstall ] || [ "$action" = purge ]; then
	systemctl disable --now queue-goblin.service 2>/dev/null || true
	rm -f "$UNIT" "$BIN" "$DROPIN"
	rmdir "$DROPINS" 2>/dev/null || true
	# rename-compat: begin
	# What is left of Gluarr's layout goes too: its unit, drop-in and
	# program, as they were or as the move kept them, and the shim.
	systemctl disable --now gluarr.service 2>/dev/null || true
	rm -f "${OLD_UNIT:?}" "$OLD_UNIT.migrated" "$OLD_DROPINS/10-credentials.conf" "$OLD_DROPINS.migrated/10-credentials.conf" "$OLD_BIN.migrated"
	rmdir "$OLD_DROPINS" "$OLD_DROPINS.migrated" 2>/dev/null || true
	if is_shim "$OLD_BIN"; then rm -f "${OLD_BIN:?}"; fi
	# rename-compat: end
	if [ "$action" = purge ]; then
		rm -rf "$DROPINS" "$ETC" "$DATA" "$SNAPS" "$ETC.pre-restore" "$DATA.pre-restore" "$DROPINS.pre-restore" "$ETC.restore-new" "$DATA.restore-new" "$DROPINS.restore-new"
		# rename-compat: begin
		rm -rf "${OLD_DROPINS:?}" "$OLD_DROPINS.migrated" "${OLD_ETC:?}" "${OLD_DATA:?}"
		rm -f "${OLD_BIN:?}"
		if id "$OLD_NAME" >/dev/null 2>&1; then userdel "$OLD_NAME"; fi
		# rename-compat: end
		systemctl daemon-reload
		if id queue-goblin >/dev/null 2>&1; then userdel queue-goblin; fi
		say "Queue Goblin is removed, with its settings, keys, data and snapshots."
	else
		systemctl daemon-reload
		say "Queue Goblin is removed. Its settings and keys ($ETC), data ($DATA) and snapshots ($SNAPS) stay; --purge removes them."
	fi
	exit 0
fi

# --- add one key ------------------------------------------------------------------

if [ "$action" = add-key ]; then
	valid_name "$keyname" || die "a key's name is 1 to 40 of a-z, 0-9 and _, like sonarr_key"
	if key_like "$keyname"; then
		die "that name looks like the key itself. Give a name, like sonarr_key; the script then asks for the key."
	fi
	[ "$keyname" != master_key ] ||
		die "master_key is Queue Goblin's own key and is never replaced: every setting saved in the web UI would be lost"
	if [ ! -f "$UNIT" ] || [ ! -f "$ENVF" ] || ! id queue-goblin >/dev/null 2>&1; then
		die "install Queue Goblin first: sudo $self"
	fi
	check_escapes
	check_key_paths
	# Also for after prepare_keys: key_of takes a key file in $SECRETS for
	# the credential of its name, which is what migrate_secrets makes of
	# it and points the settings at.
	check_roles
	# Before the key is asked for: the restart would make Queue Goblin open the
	# saved settings with whatever master key is there then.
	check_master_key
	# The key the admin's own master key is, by any spelling: storing
	# another key there would replace it.
	if [ "$(master_named "$(key_ref "$keyname")" || true)" = own ]; then
		die "QUEUE_GOBLIN_MASTER_KEY_FILE in $ENVF names the key $keyname, so storing a key as $keyname would replace Queue Goblin's master key, and every setting saved in the web UI would be lost with it. Give the key another name; nothing was changed."
	fi
	key=""
	if [ -t 0 ]; then
		key=$(ask_secret "Key for $keyname (not shown as you type)")
	else
		IFS= read -r key || :
	fi
	key=${key%$'\r'}
	[ -n "$key" ] || die "no key given"
	prepare_keys
	replaced=0
	key_exists "$keyname" && replaced=1
	printf '%s' "$key" | store_key "$keyname"
	key=""
	write_dropin
	systemctl daemon-reload
	systemctl restart queue-goblin.service
	if [ "$replaced" -eq 1 ]; then say "Replaced the key $keyname and restarted Queue Goblin."; else say "Stored the key $keyname and restarted Queue Goblin."; fi
	if ! grep -Eq "^QUEUE_GOBLIN_[A-Z0-9_]+_FILE=$(key_ref "$keyname")\$" "$ENVF"; then
		say "To use it, set the app's address and this in $ENVF, then: sudo systemctl restart queue-goblin"
		say "  $(key_hint "$keyname")=$(key_ref "$keyname")"
	fi
	exit 0
fi

# --- keys an upgrade keeps ----------------------------------------------------

# Before anything is built, made or installed.
check_escapes
check_key_paths
check_roles
check_master_key
check_kept_keys

# --- build -----------------------------------------------------------------

go_new_enough() {
	local v
	v=$(go env GOVERSION 2>/dev/null) || return 1
	v=${v#go}
	local major=${v%%.*} rest=${v#*.}
	local minor=${rest%%.*}
	[ "$major" -gt 1 ] || { [ "$major" -eq 1 ] && [ "${minor%%[!0-9]*}" -ge 27 ]; }
}

# A VERSION file beside the script (an exported copy has no git history)
# names the version ahead of git describe. It goes into the build's flags,
# so only a plain version is taken.
if [ -f "$HERE/VERSION" ]; then
	version=$(head -n 1 -- "$HERE/VERSION" | tr -d '\r')
	[[ $version =~ ^[A-Za-z0-9][A-Za-z0-9._+-]{0,63}$ ]] ||
		die "VERSION in $HERE does not hold a version (1 to 64 of letters, digits and . _ + -, on its first line); fix it or remove it, then run this again; nothing was changed"
else
	version=$(git -C "$HERE" describe --always --dirty 2>/dev/null || echo dev)
fi
ldflags="-s -w -X main.version=$version"
# The commit goes in too, for `queue-goblin version` and the support
# bundle: from the COMMIT file an exported copy carries beside VERSION, or
# else from git in a checkout (no VERSION file). Only a plain hex id.
if [ -f "$HERE/COMMIT" ]; then
	commit=$(head -n 1 -- "$HERE/COMMIT" | tr -d '\r')
	[[ $commit =~ ^[0-9a-f]{7,64}$ ]] ||
		die "COMMIT in $HERE does not hold a commit id (7 to 64 of 0-9 and a-f, on its first line); fix it or remove it, then run this again; nothing was changed"
	ldflags="$ldflags -X main.commit=$commit"
elif [ ! -f "$HERE/VERSION" ]; then
	commit=$(git -C "$HERE" rev-parse HEAD 2>/dev/null || true)
	if [[ $commit =~ ^[0-9a-f]{7,64}$ ]]; then
		ldflags="$ldflags -X main.commit=$commit"
	fi
fi
if [ -n "$binary" ]; then
	[ -f "$binary" ] || die "no such file: $binary"
	cp -- "$binary" "$tmp/queue-goblin"
elif [ -f "$HERE/go.mod" ] && command -v go >/dev/null && go_new_enough; then
	say "Building Queue Goblin $version with $(go env GOVERSION)..."
	(cd "$HERE" && CGO_ENABLED=0 GOFLAGS=-trimpath GOTOOLCHAIN=local GOCACHE="$tmp/cache" GOPATH="$tmp/gopath" \
		go build -ldflags "$ldflags" -o "$tmp/queue-goblin" ./cmd/queue-goblin)
elif [ -f "$HERE/go.mod" ] && command -v docker >/dev/null; then
	image=$(awk '/^FROM / {for (i = 2; i <= NF; i++) if ($i ~ /^golang/) {print $i; exit}}' "$HERE/Dockerfile")
	[ -n "$image" ] || die "cannot find the Go image in the Dockerfile"
	say "Building Queue Goblin $version in $image..."
	docker run --rm -v "$HERE:/src:ro" -v "$tmp:/out" -w /src -e CGO_ENABLED=0 -e GOFLAGS=-trimpath \
		-e GOCACHE=/tmp/cache "$image" go build -ldflags "$ldflags" -o /out/queue-goblin ./cmd/queue-goblin
else
	die "install Go 1.27 or newer, or Docker, and run this again. Or use the container (docs/install.md)."
fi
# Whether this run upgrades an install (a unit, a program or data are
# here), with another program: judged now, before this run makes folders
# or sets a password. It then takes a snapshot below.
# While an upgrade has not finished (upgrade_pending), its snapshot is
# kept and no new one is taken: BIN may be the new program that failed,
# and the data what it changed. Otherwise the checks run here, before
# anything is stopped or changed.
snap_want=0
pending=""
if [ "$renamed_now" -eq 0 ] && { [ -e "$UNIT" ] || [ -e "$BIN" ] || [ -n "$(ls -A -- "$DATA" 2>/dev/null)" ]; } &&
	{ [ ! -f "$BIN" ] || [ "$(cksum <"$tmp/queue-goblin")" != "$(cksum <"$BIN")" ]; }; then
	snap_want=1
	pending=$(upgrade_pending)
	[ -n "$pending" ] || snapshot_check queue-goblin
fi

# --- user and folders ---------------------------------------------------------

nologin=$(command -v nologin || echo /usr/sbin/nologin)
if id queue-goblin >/dev/null 2>&1; then
	check_existing_account
elif group_db | awk -F: '$1 == "queue-goblin" { found = 1 } END { exit !found }'; then
	die "a group named queue-goblin exists without a queue-goblin account; its members could read Queue Goblin's settings and keys. Remove the group, then run this again"
else
	useradd --system --user-group --home-dir "$DATA" --no-create-home --shell "$nologin" queue-goblin
fi
# A new account too: useradd may give it IDs that other entries already use.
check_account_ids
# Run candidate code only after validating the unprivileged account.
check_privilege_tool
chmod 0711 "$tmp"
{ [ -x "$tmp/queue-goblin" ] && chmod 0755 "$tmp/queue-goblin" &&
	probe_queue_goblin "$tmp/queue-goblin" help >/dev/null 2>&1; } ||
	die "the new program does not run from $tmp: it is for another kind of machine, or that folder does not allow running programs (noexec). For noexec, run this again with TMPDIR set to a folder that allows them and that the queue-goblin user can reach, for example: sudo env TMPDIR=/var/tmp bash $self"
# Only the first line: a build that knows its commit prints it on a second.
version=$({ probe_queue_goblin "$tmp/queue-goblin" version 2>/dev/null || true; } | head -n 1 | grep . || printf '%s' "$version")
install -d -m 0750 -o root -g queue-goblin "$ETC"
install -d -m 0700 -o queue-goblin -g queue-goblin "$DATA"

new=0
[ -f "$ENVF" ] || new=1

# --- the admin password, before anything is installed ---------------------------

# A first install on a terminal asks for the admin password before it
# installs anything. The new program sets it from the script's temporary
# folder (which the queue-goblin user may pass through, not list), so Queue Goblin never
# opens browser setup and never makes or logs a setup code. A program the
# queue-goblin user cannot run from there stops it before the password is asked
# for. Up to 3 tries; Ctrl-C (130), a SIGTERM (143), a program the queue-goblin
# user cannot run (126) or no way to run it as that user (127) stops at
# once. A Ctrl-C reaches the whole process group, this script too, and
# runuser ends itself by the same signal once queue-goblin passwd has ended
# (util-linux runuser 2.41 keeps queue-goblin passwd in this process group; on a
# SIGTERM it also ends queue-goblin passwd with SIGTERM, then itself). The traps
# keep the script going, to say what it did not do; they set sig, apart
# from rc, so a signal that comes between tries, or as a try ends by
# itself, still stops, and they end with the password step. The script
# stops here when no password was set, or a signal came: before the
# program, the settings, the keys, the drop-in or the unit are installed
# or changed, so nothing it installs can start later on its own, and a
# service an earlier run installed keeps running as it was.
if [ "$new" -eq 1 ] && [ "$prompt" -eq 1 ] && [ ! -e "$DATA/admin.json" ] && [ ! -L "$DATA/admin.json" ]; then
	say ""
	answer=$(ask "Choose the admin password now? [Y/n]")
	case $answer in
	[nN]*) ;;
	*)
		chmod 0711 "$tmp"
		chmod 0755 "$tmp/queue-goblin"
		# First, whether the queue-goblin user can run the program from there at
		# all, before the password is typed (libpam-tmpdir, for one, gives
		# root a TMPDIR that only root can reach).
		rc=0
		as_queue-goblin "$tmp/queue-goblin" help >/dev/null || rc=$?
		case $rc in 0 | 127) ;; *) rc=126 ;; esac
		if [ "$rc" -eq 0 ]; then
			tries=0
			rc=1
			sig=0
			trap 'sig=130' INT
			trap 'sig=143' TERM
			while [ "$tries" -lt 3 ] && [ "$sig" -eq 0 ]; do
				tries=$((tries + 1))
				rc=0
				# env takes every word with a = before its program for a
				# setting, so the program's path (TMPDIR's, which may hold
				# one) goes to sh as $0, never to env: else env could run
				# the system's passwd. sh execs it: the same process, exit
				# codes and signals.
				# shellcheck disable=SC2016 # $0 is for sh
				as_queue-goblin env QUEUE_GOBLIN_DATA_DIR="$DATA" /bin/sh -c 'exec "$0" passwd' "$tmp/queue-goblin" </dev/tty || rc=$?
				case $rc in 0 | 126 | 127 | 130 | 143) break ;; esac
				[ "$tries" -ge 3 ] || [ "$sig" -ne 0 ] || say "No password was set; try again ($((tries + 1)) of 3)."
			done
			trap - INT TERM
			[ "$sig" -eq 0 ] || rc=$sig
		fi
		if [ "$rc" -ne 0 ] || [ ! -e "$DATA/admin.json" ]; then
			if [ "$rc" -eq 126 ]; then
				say "The queue-goblin user cannot run the new program from $tmp: it cannot reach that folder, or the folder does not allow running programs (noexec). Run this again with TMPDIR set to a folder that allows them and that the queue-goblin user can reach, for example: sudo env TMPDIR=/var/tmp bash $self" >&2
			fi
			case $rc in 130 | 143) ;; *) rc=1 ;; esac
			if [ -e "$UNIT" ]; then
				say "The Queue Goblin service an earlier run installed was left as it was: its program, settings and keys are unchanged, and it was not restarted." >&2
			fi
			if [ -e "$DATA/admin.json" ]; then
				printf 'queue-goblin install: %s\n' "the admin password was set, but the script was stopped before it installed or changed the program, settings, keys or service, and nothing was started. Run this again to finish." >&2
			else
				printf 'queue-goblin install: %s\n' "no admin password was set, so the program, settings, keys and service were not installed or changed, and nothing was started. Run this again, or answer n to choose the password in the browser with a setup code." >&2
			fi
			exit "$rc"
		fi
		;;
	esac
fi

# --- snapshot before an upgrade ------------------------------------------------

# An upgrade that replaces the program (or installs one where a unit or
# data is left) first stops Queue Goblin and takes a snapshot (checked
# above, before anything changed): here, after the password step, which
# leaves an earlier service as it was when it stops the script. So the
# folders' own owner and mode in it are the ones this script sets. The
# rename above took its own. The same program again takes none, and while
# an upgrade has not finished none is taken either, so rerunning after a
# failed upgrade (with any program) keeps the snapshot from before it.
if [ "$snap_want" -eq 1 ] && [ -n "$pending" ]; then
	snap_name=$pending
	say "The last upgrade did not finish (Queue Goblin did not answer after it), so the snapshot taken before it is kept and no new one is taken: sudo $self --restore ${snap_name%%-*} puts it back."
elif [ "$snap_want" -eq 1 ]; then
	snap_en=0 snap_ac=0
	if systemctl is-enabled --quiet queue-goblin.service 2>/dev/null; then snap_en=1; fi
	if systemctl is-active --quiet queue-goblin.service 2>/dev/null; then snap_ac=1; fi
	if [ "$snap_ac" -eq 1 ]; then
		say "Stopping Queue Goblin for the snapshot."
		systemctl stop queue-goblin.service || die "systemctl cannot stop queue-goblin.service for the snapshot; nothing was changed"
		snap_stopped=1
	fi
	snapshot_take queue-goblin upgrade "$snap_en" "$snap_ac" ||
		die "cannot write the snapshot in $SNAPS (is the disk full?); the program, settings, keys and data were not changed"
	# The record of the upgrade under way, written with its mode: until
	# Queue Goblin answers after it, this snapshot is kept.
	if ! { install -m 0600 -o root -g root /dev/null "$SNAPS/.upgrade-pending" &&
		printf 'snapshot=%s\n' "$snap_name" >>"$SNAPS/.upgrade-pending"; }; then
		die "cannot write the record of the upgrade in $SNAPS (is the disk full?); the program, settings, keys and data were not changed"
	fi
	say "Snapshot: $SNAPS/$snap_name (sudo $self --restore ${snap_name%%-*} puts it back)."
fi

# --- program, settings, keys --------------------------------------------------

# From here on a run that stops never starts Queue Goblin on its way out.
snap_stopped=0
[ -z "${snap_name:-}" ] || upgrade_hint=1
install -m 0755 -o root -g root "$tmp/queue-goblin" "$BIN"
# rename-compat: begin
# Where the move kept an old gluarr program, gluarr runs queue-goblin with a
# notice, so scripts and habits keep working until 1.2.
if rename_done bin; then
	{
		printf '#!/bin/sh\n# queue-goblin rename shim\n'
		printf 'echo "gluarr is now queue-goblin; this name works until 1.2." >&2\n'
		# shellcheck disable=SC2016 # "$@" is for the shim
		printf 'exec %s "$@"\n' "$(printf '%q' "$BIN")"
	} >"$tmp/shim"
	install -m 0755 -o root -g root "$tmp/shim" "$OLD_BIN"
fi
# rename-compat: end
if [ "$new" -eq 1 ]; then
	install -m 0640 -o root -g queue-goblin "$HERE/packaging/queue-goblin.env" "$ENVF"
fi
prepare_keys
if own_master_key; then
	if key_exists master_key; then
		say "Warning: QUEUE_GOBLIN_MASTER_KEY_FILE in $ENVF names your own master key, which Queue Goblin uses in place of the one this script keeps. Removing that line switches Queue Goblin to the master key this script keeps; if the settings saved in the web UI were sealed with your key, first move $DATA/settings.json aside (they are lost with it)."
	else
		say "Warning: QUEUE_GOBLIN_MASTER_KEY_FILE in $ENVF names your own master key. This script made no key of its own, since one would not open $DATA/settings.json: keep that line."
	fi
fi

# --- questions ---------------------------------------------------------------

# Where to set up the apps: asked once, on a first install with a terminal.
if [ -z "$mode" ]; then
	mode=gui
	if [ "$new" -eq 1 ] && [ "$prompt" -eq 1 ]; then
		say ""
		while :; do
			answer=$(ask "Set up your apps in the browser (recommended) or here? [browser/here]")
			case $answer in
			"" | [bB]*) break ;;
			[hH]*)
				mode=terminal
				break
				;;
			*) say "  Answer browser or here." ;;
			esac
		done
	fi
fi

if [ "$mode" = terminal ]; then
	say ""
	say "Queue Goblin needs the address and API key of each app."
	say "Leave an address empty to skip that app. Keys are not shown as you type."
	for app in Sonarr Radarr Prowlarr; do
		up=$(printf '%s' "$app" | tr '[:lower:]' '[:upper:]')
		low=$(printf '%s' "$app" | tr '[:upper:]' '[:lower:]')
		while :; do
			url=$(ask "$app address, like http://$low.lan:port")
			if ! plain_value "$url"; then
				say "  It cannot hold a quote, a backslash or a control character."
				continue
			fi
			case $url in
			"" | http://?* | https://?*) break ;;
			*) say "  It must start with http:// or https://." ;;
			esac
		done
		[ -n "$url" ] || continue
		key=$(ask_secret "$app API key (Settings → General → API Key)")
		[ -n "$key" ] || {
			say "  No key, so $app is skipped."
			continue
		}
		app_key_free "${low}_key" "$app"
		printf '%s' "$key" | store_key "${low}_key"
		key=""
		setting "QUEUE_GOBLIN_${up}_URL" "$url"
		setting "QUEUE_GOBLIN_${up}_API_KEY_FILE" "$(key_ref "${low}_key")"
	done
	say "Add the other apps under Settings in the web UI, or with: sudo $self --add-key NAME"
fi

# How browsers reach Queue Goblin: asked on a first install with a terminal.
if [ "$new" -eq 1 ] && [ "$prompt" -eq 1 ]; then
	say ""
	while :; do
		proxy=$(ask "Your reverse proxy's address, if Queue Goblin will be behind one (empty if not)")
		plain_value "$proxy" && break
		say "  It cannot hold a quote, a backslash or a control character."
	done
	if [ -n "$proxy" ]; then
		setting QUEUE_GOBLIN_TRUSTED_PROXIES "$proxy"
	else
		answer=$(ask "No reverse proxy: allow signing in over plain HTTP? Only on a network you trust [y/N]")
		case $answer in
		[yY]*) setting QUEUE_GOBLIN_ALLOW_HTTP 1 ;;
		*) say "  Then give Queue Goblin a certificate: set QUEUE_GOBLIN_TLS_CERT_FILE and QUEUE_GOBLIN_TLS_KEY_FILE in $ENVF." ;;
		esac
	fi
fi

# --- service -----------------------------------------------------------------

# Again now the keys are prepared (a first install's settings file is only
# here now, and key files moved into credentials point settings at new
# names), before the service is installed or started.
check_roles
install -m 0644 -o root -g root "$HERE/packaging/queue-goblin.service" "$UNIT"
write_dropin
systemctl daemon-reload
systemctl enable queue-goblin.service >/dev/null 2>&1 ||
	die "systemctl cannot enable queue-goblin.service; see why with: sudo systemctl enable queue-goblin"
upgrade_hint=0
systemctl restart queue-goblin.service

listen=$(get_setting QUEUE_GOBLIN_LISTEN)
if ! service_up; then
	journalctl -u queue-goblin.service -n 20 --no-pager >&2 || true
	if [ -n "${snap_name:-}" ]; then
		die "Queue Goblin did not start; the log is above. Fix $ENVF, then: sudo systemctl restart queue-goblin. There is no automatic rollback: sudo $self --restore ${snap_name%%-*} puts back the snapshot taken before this upgrade"
	fi
	die "Queue Goblin did not start; the log is above. Fix $ENVF, then: sudo systemctl restart queue-goblin"
fi
# The upgrade finished: its snapshot is pruned as any other from now on.
rm -f -- "$SNAPS/.upgrade-pending" || say "Could not remove $SNAPS/.upgrade-pending; remove it by hand." >&2

port=${listen##*:}
port=${port:-8484}
scheme=http
[ -z "$(get_setting QUEUE_GOBLIN_TLS_CERT_FILE)" ] || scheme=https
# Not every hostname command has -I, and a minimal system may have none.
host=$({ hostname -I 2>/dev/null || true; } | awk '{print $1}')
urlhost=${host:-this-machine}
case $urlhost in *:*) urlhost="[$urlhost]" ;; esac # IPv6, in a URL
say ""
say "Queue Goblin $version is running."
say "  Open:      $scheme://$urlhost:$port"
if [ "$mode" = gui ]; then
	say "             Open it and add your apps under Settings."
fi
if [ ! -f "$DATA/admin.json" ]; then
	say "  Setup code: sudo -u queue-goblin env QUEUE_GOBLIN_DATA_DIR=$DATA $BIN setup-code"
	say "             (or the newest line of: sudo journalctl -u queue-goblin | grep 'one-time setup code')"
fi
if ! grep -Eiq '^QUEUE_GOBLIN_(ALLOW_HTTP=(1|true|yes|on)[[:space:]]*$|TRUSTED_PROXIES=.|TLS_CERT_FILE=.)' "$ENVF"; then
	say "  Sign-in:   over plain HTTP only from this machine. From another, use"
	say "             ssh -L $port:127.0.0.1:$port you@${host:-this-machine}, then open http://127.0.0.1:$port"
	say "             (or put Queue Goblin behind HTTPS: see $ENVF)."
fi
if [ "$creds" -eq 1 ]; then
	say "  Keys:      encrypted in $CREDS; add one: sudo $self --add-key NAME"
else
	say "  Keys:      in $SECRETS (systemd $sdver cannot encrypt them); add one: sudo $self --add-key NAME"
fi
say "  Settings:  $ENVF (then: sudo systemctl restart queue-goblin)"
say "  Logs:      journalctl -u queue-goblin -f"
# rename-compat: begin
# Written last, by the first install that finishes after the move, so
# --undo-rename can tell what changed after it.
if rename_done complete && [ -z "$(rename_get program)" ]; then rename_mark "program=$(bin_print)" || true; fi
# rename-compat: end
finished=1
