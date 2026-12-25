#!/bin/sh
# Updates logs-aggregator on this server to a version, or goes back to one (ADR 0086):
# "Update" in docs/DEPLOY.md.
#
#     sh update.sh VERSION [COPY]        run in the install folder
#
# With a newer format of the store it first copies the store to store-copy. A COPY that is
# given is put in place of the store. When a check fails it prints the command that goes
# back, and does not go back by itself. It can be run again after it stopped anywhere.
#
# Everything is in functions, and the last line starts it, so half a download does nothing.

REPO=https://raw.githubusercontent.com/samred-adebayo/logs-aggregator
GUIDE=https://github.com/samred-adebayo/logs-aggregator/blob/main/docs/DEPLOY.md
BY_HAND=$GUIDE#copy-the-store-before-an-update-that-changes-its-format

say() {
	printf '%s\n' "$*"
}

# Every failure ends here, and on_exit says what was changed.
fail() {
	reason=$*
	exit 1
}

usage() {
	fail "usage: sh update.sh VERSION [COPY], in the install folder. VERSION is such as v0.1.1, and COPY is a folder with a copy of the store."
}

# Whether it is exactly vX.Y.Z. It goes into an address, a sed expression and commands.
is_version() {
	case $1 in
	*[!v0-9.]*) return 1 ;;
	v*.*.*) ;;
	*) return 1 ;;
	esac
	rest=${1#v}
	first=${rest%%.*}
	rest=${rest#*.}
	for part in "$first" "${rest%%.*}" "${rest#*.}"; do
		case $part in
		'' | *[!0-9]*) return 1 ;;
		esac
	done
}

# A word as it has to be typed in a shell.
quoted() {
	case $1 in
	*[!A-Za-z0-9_./-]*) printf "'%s'" "$(printf '%s' "$1" | sed "s/'/'\\\\''/g")" ;;
	*) printf '%s' "$1" ;;
	esac
}

# The command that runs this script for a version, with a copy if one is given.
command_for() {
	if [ -z "${2-}" ]; then
		printf 'sh update.sh %s' "$1"
	elif [ "$2" = "$dir/store-copy" ]; then
		printf 'sh update.sh %s store-copy' "$1"
	else
		printf 'sh update.sh %s %s' "$1" "$(quoted "$2")"
	fi
}

as_root() {
	if [ "$user" = 0 ]; then
		"$@"
	else
		sudo "$@"
	fi
}

# The folder's real path, without symbolic links, or the path as given if it can't be entered.
real() {
	(cd -P -- "$1" 2>/dev/null && pwd -P) || printf '%s\n' "$1"
}

# The value of a setting in the .env file that is given.
setting() {
	sed -n "s/^$1=//p" "$2" | tail -n 1 | sed "s/[[:space:]].*//; s/^[\"']//; s/[\"']\$//"
}

# The containers of a service, not the one-off ones of "docker compose run".
containers() {
	docker ps -a --no-trunc --filter "label=com.docker.compose.project=$project" \
		--filter "label=com.docker.compose.service=$1" --filter "label=com.docker.compose.oneoff=False" \
		--format '{{.ID}}'
}

# Docker 29 leaves a container whose start failed, on a taken port for one, with no network,
# and "up" starts that same container. Without it, "up" makes a new one. The volumes stay.
remove_unconnected() {
	found=$(containers "$1") || return 1
	for id in $found; do
		networks=$(docker inspect --format '{{len .NetworkSettings.Networks}}' "$id") || return 1
		[ "$networks" = 0 ] || continue
		say "Removing the $1's container, which has no network. A new one is made."
		docker rm -f "$id" >/dev/null || return 1
	done
}

# Every start goes through here. The first argument is the version, or nothing for the one
# in .env, and the others are the services.
up() {
	with=$1
	shift
	remove_unconnected hub && remove_unconnected agent || return 1
	if [ -n "$with" ]; then
		LOGS_AGGREGATOR_VERSION=$with docker compose up -d "$@"
	else
		docker compose up -d "$@"
	fi
}

page_status() {
	curl --noproxy '*' -s -o /dev/null -m 5 -w '%{http_code}' http://127.0.0.1:7071/api/containers || true
}

# Waits until the page answers, with or without asking for the password.
wait_page() {
	end=$(($(date +%s) + $1))
	while :; do
		answer=$(page_status)
		case $answer in
		200 | 401) return 0 ;;
		esac
		[ "$(date +%s)" -lt "$end" ] || return 1
		sleep 1
	done
}

# Each service's state and how often Docker has started it again.
states() {
	for service in hub agent; do
		id=$(containers "$service") || return 1
		[ -n "$id" ] || return 1
		docker inspect --format "$service {{.State.Status}} {{.RestartCount}}" "$(printf '%s\n' "$id" | head -n 1)" || return 1
	done
}

both_run() {
	now=$(states 2>/dev/null) || return 1
	[ "$(printf '%s\n' "$now" | grep -c ' running ')" = 2 ]
}

# ---- what is said and done when it ends ----

# The command that goes back from a version that failed its checks.
way_back() {
	back=$running
	back_format=$running_format
	if [ "$running" = "$version" ]; then
		back=$previous
		back_format=$previous_format
	fi
	if [ -z "$back" ]; then
		say "No version from before is known here, so there is no command that goes back."
		return
	fi
	if [ -z "$back_format" ] || [ "$back_format" -ge "$target_format" ]; then
		say "To go back to $back:"
		say "    $(command_for "$back")"
	elif [ -e "$dir/store-copy" ]; then
		say "To go back to $back:"
		say "    $(command_for "$back" "$dir/store-copy")"
		say "That deletes the hub's store and puts the copy $dir/store-copy in its place. Lines from"
		say "after the copy come back only as far as Docker still has them. By hand, it is:"
		say "    $BY_HAND"
	else
		say "$back can't open the store of $version, and there is no copy of the store to go back to $back with."
	fi
}

on_exit() {
	status=$?
	trap '' HUP INT TERM
	set +e
	if [ -n "$dir" ]; then
		rm -f "$dir/.env.new" "$dir/compose.yaml.running" "$dir/compose.yaml.target"
	fi
	[ "$status" != 0 ] || return 0
	{
		say ""
		say "update.sh: ${reason:-it was stopped.}"
		if [ "$reached" = no ]; then
			if [ "$stopped" = yes ]; then
				as_root rm -rf "$dir/store-copy.new"
				say "Starting $running again."
				up "$running" || say "It could not be started."
			fi
			say "Nothing was changed: .env and the store are as they were."
			if [ -n "$running" ]; then
				if both_run; then
					say "logs-aggregator $running runs."
				else
					say "logs-aggregator $running does not run. Once the cause is put right, this starts it:"
					say "    $(command_for "$running")"
				fi
			fi
		elif [ "$restoring" = yes ]; then
			say ".env has version $version, and the restore of the store did not finish. The copy is"
			say "still there. Run the same command again:"
			say "    $(command_for "$version" "$copy")"
		else
			say ".env has version $version."
			[ -z "$copy" ] || say "The store was replaced by the copy $copy."
			[ "$made" = no ] || say "The copy of the store from before is in $dir/store-copy."
			way_back
		fi
	} >&2
}

# ---- 1: what is there, without changing anything ----

# The format of the store that a version has, in $format. v0.1.0 and v0.1.1 were released
# before the file that says it.
read_format() {
	case $1 in
	v0.1.0 | v0.1.1) format=2 ;;
	*)
		format=$(curl -fsSL "$REPO/$1/deploy/store-format") || return 1
		case $format in
		'' | *[!0-9]* | ??????*) return 1 ;;
		esac
		;;
	esac
}

check() {
	[ "$#" -ge 1 ] && [ "$#" -le 2 ] || usage
	version=$1
	is_version "$version" || usage
	if [ "$#" = 2 ]; then
		[ -n "$2" ] || usage
		copy=${2%/}
	fi

	command -v curl >/dev/null 2>&1 || fail "curl is not installed. Install it."
	command -v docker >/dev/null 2>&1 || fail "Docker is not installed."
	found=$(docker version --format '{{.Server.Version}}' 2>&1) ||
		fail "Docker does not answer. Is it running, and may this user run docker? It said: $found"
	docker compose version >/dev/null 2>&1 || fail "the Compose plugin is not installed."
	user=$(id -u) || fail "the user's number can't be read."

	here=$(pwd -P) || fail "this folder can't be read."
	if [ ! -f compose.yaml ] || [ ! -f .env ] ||
		! grep -q '^name: logs-aggregator[[:space:]]*$' compose.yaml ||
		! grep -q 'ghcr.io/samred-adebayo/logs-aggregator-hub:' compose.yaml; then
		fail "$here is not the folder of an install: it needs this project's compose.yaml and .env. Run the script in that folder."
	fi
	env_version=$(setting LOGS_AGGREGATOR_VERSION .env) || fail ".env can't be read."
	[ -n "$env_version" ] || fail ".env has no line that starts LOGS_AGGREGATOR_VERSION=."
	dir=$here
	# The copy's folder may be one that only root can enter, so the path is not looked at here.
	case $copy in
	'' | /*) ;;
	*) copy=$dir/${copy#./} ;;
	esac

	project=${COMPOSE_PROJECT_NAME-}
	[ -n "$project" ] || project=$(setting COMPOSE_PROJECT_NAME .env)
	project=${project:-logs-aggregator}
	export COMPOSE_PROJECT_NAME="$project"

	# The containers of this project must belong to this folder.
	others=$(docker ps -a --filter "label=com.docker.compose.project=$project" \
		--format '{{.Label "com.docker.compose.project.working_dir"}}') || fail "Docker can't list its containers."
	while IFS= read -r other; do
		[ -n "$other" ] || continue
		[ "$(real "$other")" = "$dir" ] ||
			fail "there are containers of $project, which belong to the folder $other. Run the script in that folder."
	done <<EOF
$others
EOF

	# What runs is what its containers were made of, not what .env says: a run that stopped
	# after it changed .env must still see the old version.
	id=
	for service in hub agent; do
		id=$(containers "$service") || fail "Docker can't list its containers."
		id=$(printf '%s\n' "$id" | head -n 1)
		[ -z "$id" ] || break
	done
	if [ -n "$id" ]; then
		image=$(docker inspect --format '{{.Config.Image}}' "$id") || fail "the container $id could not be looked at."
		found=${image##*:}
	else
		found=$env_version
	fi
	is_version "$found" || fail "the version that runs can't be told from \"$found\"."
	running=$found

	read_format "$running" || fail "the store's format of $running could not be read from $REPO/$running/deploy/store-format."
	running_format=$format
	read_format "$version" ||
		fail "the store's format of $version could not be read from $REPO/$version/deploy/store-format. Is there such a version?"
	target_format=$format

	# For a run that only checks and starts again, the way back is in .env.old.
	if [ "$running" = "$version" ] && [ -f .env.old ]; then
		found=$(setting LOGS_AGGREGATOR_VERSION .env.old) || found=
		if is_version "$found" && [ "$found" != "$version" ]; then
			previous=$found
			if read_format "$previous"; then
				previous_format=$format
			fi
		fi
	fi

	if [ -e store-copy.restoring ] && [ -z "$copy" ]; then
		found=$(sed -n 1p store-copy.restoring)
		from=$(sed -n 2p store-copy.restoring)
		fail "a restore of the store did not finish, so the store may be incomplete. This finishes it:
    $(command_for "$found" "$from")"
	fi
}

# ---- 2: what to do ----

# Looks into a copy of the store as root: $seen says what is missing, "wal" or "ok".
look_into() {
	seen=$(as_root sh -c 'for f in logs.db hub.pem; do [ -s "$1/$f" ] || { echo "$f"; exit 0; }; done
		if [ -s "$1/logs.db-wal" ]; then echo wal; else echo ok; fi' sh "$1") ||
		fail "the copy $1 could not be looked at."
}

# The format of a copy's store, in $copy_format: the 4 bytes at offset 60 of logs.db.
read_copy_format() {
	bytes=$(as_root od -An -tu1 -j60 -N4 "$1/logs.db") || fail "$1/logs.db could not be read."
	# shellcheck disable=SC2086
	set -- $bytes
	[ "$#" = 4 ] || fail "logs.db of the copy is not a store: it is too short."
	copy_format=$(($1 * 16777216 + $2 * 65536 + $3 * 256 + $4))
}

decide() {
	if [ -z "$copy" ] && [ "$target_format" -lt "$running_format" ]; then
		found=
		[ ! -e store-copy ] || found="
    $(command_for "$version" "$dir/store-copy")"
		fail "$version has an older store format ($target_format) than $running ($running_format), so its hub can't open the store.
To go back to it, give a copy of the store that it can read:$found
See $BY_HAND"
	fi
	if [ -n "$copy" ] && [ "$target_format" -gt "$running_format" ]; then
		fail "$version has a newer store format than $running, which runs. An update takes no copy: run
    $(command_for "$version")"
	fi
	need_copy=no
	[ "$target_format" -le "$running_format" ] || need_copy=yes
	if [ "$need_copy" = no ] && [ -z "$copy" ]; then
		return
	fi

	if [ "$user" != 0 ]; then
		command -v sudo >/dev/null 2>&1 || fail "sudo is not installed. Install it, or run this script as root."
		if [ -z "$copy" ]; then
			say "$version has a newer store format, so the store is copied first. sudo is used to measure, make"
			say "and replace that copy. sudo may ask for your own password."
		else
			say "sudo is used to read the copy of the store and to put it back. sudo may ask for your own password."
		fi
	fi
	[ -n "$copy" ] || return 0

	look_into "$copy"
	case $seen in
	ok) ;;
	wal)
		fail "$copy has a logs.db-wal with content, so the format of its store can't be known for certain.
Nothing was done with it. It can be put back by hand: $BY_HAND"
		;;
	*) fail "$copy is not a copy of the store: it has no $seen." ;;
	esac
	read_copy_format "$copy"
	[ "$copy_format" -le "$target_format" ] ||
		fail "the store in $copy has format $copy_format, which $version can't open: it knows $target_format."
}

# Says who changed compose.yaml. It is never written.
compare_compose() {
	base=$running
	if [ "$running" = "$version" ] && [ -n "$previous" ]; then
		base=$previous
	fi
	for pair in "$base running" "$version target"; do
		url=$REPO/${pair% *}/deploy/compose.yaml
		curl -fsSL -o "compose.yaml.${pair#* }" "$url" || fail "$url could not be downloaded."
	done
	if cmp -s compose.yaml compose.yaml.target; then
		:
	elif cmp -s compose.yaml.running compose.yaml.target; then
		say "Your compose.yaml differs from the release's. Only you changed it: there is nothing to do."
	elif cmp -s compose.yaml compose.yaml.running; then
		say "$version has a new compose.yaml, and yours is still the one of $base. This script leaves it."
		say "To take the new one, run this after the update:"
		say "    curl -fsSL -o compose.yaml $REPO/$version/deploy/compose.yaml && docker compose up -d"
	else
		say "compose.yaml was changed by the release $version and by you. This script leaves yours. Compare"
		say "them by hand: the table of versions says what is new."
		say "    $GUIDE#versions"
	fi
	rm -f compose.yaml.running compose.yaml.target
}

# ---- 4 to 7: pull, copy, .env, restore ----

pull() {
	LOGS_AGGREGATOR_VERSION=$version docker compose pull ||
		fail "the images of $version could not be downloaded."
}

# Refuses when the copy would not fit. The containers still run here.
check_space() {
	size=
	mount=$(docker volume inspect --format '{{.Mountpoint}}' "${project}_hub-data" 2>/dev/null) || mount=
	if [ -n "$mount" ] && found=$(as_root du -sk "$mount" 2>/dev/null); then
		size=${found%%[!0-9]*}
	fi
	free=$(df -Pk . | awk 'NR == 2 { print $4 }') || free=
	case $free in
	*[!0-9]*) free= ;;
	esac
	if [ -z "$size" ] || [ -z "$free" ]; then
		say "The free space was not checked: the store's size or the free space can't be read. Going on."
		return
	fi
	need=$((size + (size + 9) / 10))
	[ "$free" -ge "$need" ] ||
		fail "the copy of the store does not fit here. The store takes $size KiB, the copy needs $need KiB with a tenth to spare, and $free KiB are free."
	say "The store takes $size KiB, and $free KiB are free."
}

# The guide's steps up to store-copy.new.
take_copy() {
	stopped=yes
	docker compose stop || fail "the containers could not be stopped."
	as_root rm -rf "$dir/store-copy.new" || fail "$dir/store-copy.new can't be removed."
	as_root docker compose -p "$project" cp -a hub:/data "$dir/store-copy.new" || fail "the store could not be copied."
	look_into "$dir/store-copy.new"
	case $seen in
	ok | wal) ;;
	*) fail "the copy of the store has no $seen." ;;
	esac
}

copy_store() {
	as_root rm -rf "$dir/store-copy.new" || fail "$dir/store-copy.new can't be removed."
	check_space
	found=$(containers hub) || fail "Docker can't list its containers."
	if [ -z "$found" ]; then
		LOGS_AGGREGATOR_VERSION=$running docker compose create hub || fail "the hub's container could not be made."
	fi
	say "Stopping the containers and copying the store."
	take_copy
	if [ "$seen" = wal ]; then
		# Newer changes, the format among them, may be only in logs.db-wal.
		say "The hub was not stopped cleanly before. Starting and stopping it once, then copying again."
		up "$running" hub || fail "the hub of $running could not be started."
		wait_page 60 || say "The page did not answer within 60 seconds."
		take_copy
		[ "$seen" = ok ] ||
			fail "the copy still has a logs.db-wal with content, so its format can't be known. See $BY_HAND"
	fi
	read_copy_format "$dir/store-copy.new"
	if [ "$copy_format" -gt "$running_format" ]; then
		# Someone went back by hand without a copy: the older copy is the one to keep.
		as_root rm -rf "$dir/store-copy.new" || fail "$dir/store-copy.new can't be removed."
		[ "$copy_format" -le "$target_format" ] ||
			fail "the store has format $copy_format already, which is newer than $version knows ($target_format)."
		say "The store has format $copy_format already, newer than $running knows. No new copy is made."
		if [ -e store-copy ]; then
			say "The older copy $dir/store-copy stays."
		else
			say "There is no older copy to go back with."
		fi
		return
	fi
	as_root rm -rf "$dir/store-copy" || fail "the old store-copy can't be removed."
	as_root mv "$dir/store-copy.new" "$dir/store-copy" || fail "the copy can't be renamed to store-copy."
	made=yes
	say "The store is copied to $dir/store-copy"
}

change_env() {
	if [ "$env_version" != "$version" ]; then
		# cp keeps the file's mode, which the new .env then has.
		cp -p .env .env.new || fail ".env can't be written."
		sed "s/^LOGS_AGGREGATOR_VERSION=.*/LOGS_AGGREGATOR_VERSION=$version/" .env >.env.new || fail ".env can't be written."
		grep -qx "LOGS_AGGREGATOR_VERSION=$version" .env.new || fail ".env can't be written."
		cp -p .env .env.old || fail ".env.old can't be written."
		mv .env.new .env || fail ".env can't be written."
	fi
	reached=yes
}

# The guide's restore. Only here is the hub's volume deleted.
restore() {
	restoring=yes
	printf '%s\n%s\n' "$version" "$copy" >store-copy.restoring || fail "store-copy.restoring can't be written."
	say "Putting the copy $copy in place of the store. Lines from after the copy come back"
	say "only as far as Docker still has them."
	docker compose stop || fail "the containers could not be stopped."
	docker compose create || fail "the containers could not be made."
	docker compose rm -f hub || fail "the hub's container could not be removed."
	docker volume rm "${project}_hub-data" || fail "the hub's volume could not be removed."
	docker compose create || fail "the containers could not be made."
	as_root docker compose -p "$project" cp -a "$copy/." hub:/data || fail "the copy could not be put into the volume."
	rm -f store-copy.restoring || fail "store-copy.restoring can't be removed."
	restoring=no
}

# ---- 8: start and check ----

start() {
	up "" || fail "the containers could not be started. Docker's message is above. If the port is taken, stop what uses it and run the same command again."
	say "Checking it."
	if ! wait_page 120; then
		docker compose logs --tail 20 hub || true
		fail "the page did not answer on 127.0.0.1:7071 within 120 seconds. The hub's last lines are above."
	fi
	[ "$answer" = 401 ] ||
		fail "the page gives its logs without a password. Stop the hub now with \"docker compose stop hub\" in $dir, and look at compose.yaml."
	before=$(states) || fail "a container is missing."
	sleep 5
	after=$(states) || fail "a container is missing."
	for service in hub agent; do
		now=$(printf '%s\n' "$after" | grep "^$service ")
		if [ "$now" != "$(printf '%s\n' "$before" | grep "^$service ")" ] || [ "${now% *}" != "$service running" ]; then
			docker compose logs --tail 20 "$service" || true
			fail "the $service keeps restarting or has stopped. Its last lines are above."
		fi
	done
	for service in hub agent; do
		found=$(docker compose exec -T "$service" "$service" -version </dev/null) || found=
		[ "$found" = "logs-aggregator $version" ] ||
			fail "the $service does not say that it is logs-aggregator $version: it said \"$found\"."
	done
}

main() {
	set -eu
	unset CDPATH
	# A variable of the shell would win over the folder's files.
	unset LOGS_AGGREGATOR_VERSION LOGS_AGGREGATOR_MAX_SIZE COMPOSE_FILE

	reason=
	dir=
	user=
	version=
	copy=
	running=
	running_format=
	target_format=
	previous=
	previous_format=
	stopped=no
	made=no
	reached=no
	restoring=no
	trap on_exit EXIT
	trap 'exit 129' HUP
	trap 'exit 130' INT
	trap 'exit 143' TERM

	check "$@"
	decide
	compare_compose
	pull
	[ "$need_copy" = no ] || copy_store
	change_env
	[ -z "$copy" ] || restore
	start

	say ""
	say "logs-aggregator $version runs, and the page asks for the password."
	if [ "$made" = yes ]; then
		say "The store from before is copied to $dir/store-copy"
		say "It holds all your logs and the hub's key, so treat it as a secret. Once you are sure of"
		say "$version, delete it with: sudo rm -r store-copy"
	fi
}

main "$@"
