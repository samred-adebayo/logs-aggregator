#!/bin/sh
# Installs logs-aggregator on this server: steps 1 to 8 of "Install" in docs/DEPLOY.md.
#
#     sh setup.sh [folder]        the folder is ~/logs-aggregator when none is given
#
# It asks for the page's password and for nothing else. It stops at the first step that
# fails, and can be run again: what is already there stays as it is.
#
# Everything is in functions, and the last line starts it, so half a download does nothing.

VERSION=v0.1.1

GUIDE=https://github.com/samred-adebayo/logs-aggregator/blob/$VERSION/docs/DEPLOY.md
FILES=https://raw.githubusercontent.com/samred-adebayo/logs-aggregator/$VERSION/deploy

say() {
	printf '%s\n' "$*"
}

step() {
	number=$1
	doing=$2
	say ""
	say "Step $number of 8: $doing"
}

# Every failure is told here.
report() {
	reported=yes
	say "" >&2
	say "setup.sh: step $number failed ($doing): $*" >&2
	say "No later step was run. Put it right and run this script again: it keeps what is already there." >&2
}

fail() {
	report "$@"
	exit 1
}

on_exit() {
	status=$?
	if [ -n "$dir" ]; then
		rm -f "$dir/compose.yaml.download" "$dir/.env.download" "$dir/.env.new"
	fi
	if [ "$token_made" = yes ]; then
		rm -f "$dir/secrets/agent/token"
	fi
	if [ "$status" != 0 ] && [ "$reported" = no ]; then
		report "it was stopped."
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

# The value of a setting in the folder's .env.
setting() {
	sed -n "s/^$1=//p" "$folder/.env" | tail -n 1 | sed "s/[[:space:]].*//; s/^[\"']//; s/[\"']\$//"
}

check() {
	step 1 "checking what is needed, without changing anything"

	[ "$#" -le 1 ] || fail "usage: sh setup.sh [folder]"
	folder=${1-${HOME:?}/logs-aggregator}
	case $folder in
	'' | -*) fail "usage: sh setup.sh [folder]" ;;
	/*) ;;
	*) folder=$PWD/$folder ;;
	esac
	if [ -e "$folder" ] && [ ! -d "$folder" ]; then
		fail "$folder is not a folder."
	fi

	command -v curl >/dev/null 2>&1 || fail "curl is not installed. Install it."
	command -v docker >/dev/null 2>&1 || fail "Docker is not installed. Install Docker Engine 28 or newer."
	found=$(docker version --format '{{.Server.Version}}' 2>&1) ||
		fail "Docker does not answer. Is it running, and may this user run docker? It said: $found"
	major=${found%%.*}
	case $major in
	'' | *[!0-9]*) fail "Docker's version can't be read: $found" ;;
	esac
	[ "$major" -ge 28 ] || fail "this needs Docker 28 or newer, and here is $found. Update Docker."
	found=$(docker compose version --short 2>/dev/null) ||
		fail "the Compose plugin is not installed. Install version 2 or newer."
	major=${found#v}
	major=${major%%.*}
	case $major in
	'' | *[!0-9]*) fail "the version of Compose can't be read: $found" ;;
	esac
	[ "$major" -ge 2 ] || fail "this needs Compose 2 or newer, and here is $found. Update the Compose plugin."
	user=$(id -u) || fail "the user's number can't be read."
	if [ "$user" != 0 ]; then
		command -v sudo >/dev/null 2>&1 || fail "sudo is not installed. Install it, or run this script as root."
	fi

	project=${COMPOSE_PROJECT_NAME-}
	if [ -e "$folder/.env" ]; then
		there=$(setting LOGS_AGGREGATOR_VERSION) || fail "$folder/.env can't be read."
		[ -n "$there" ] || fail "$folder/.env has no line that starts LOGS_AGGREGATOR_VERSION=."
		[ "$there" = "$VERSION" ] ||
			fail "$folder/.env has version $there, and this script installs $VERSION. It does not update: see \"Update\" in $GUIDE#update"
		[ -n "$project" ] || project=$(setting COMPOSE_PROJECT_NAME)
	fi
	project=${project:-logs-aggregator}
	if [ -e "$folder/compose.yaml" ]; then
		if ! grep -q '^name: logs-aggregator[[:space:]]*$' "$folder/compose.yaml" ||
			! grep -q 'ghcr.io/samred-adebayo/logs-aggregator-hub:' "$folder/compose.yaml"; then
			fail "$folder/compose.yaml is not this project's. Give another folder."
		fi
	fi

	# An install in a second folder would act on the same containers and volumes.
	others=$(docker ps -a --filter "label=com.docker.compose.project=$project" \
		--format '{{.Label "com.docker.compose.project.working_dir"}}') || fail "Docker can't list its containers."
	here=$(real "$folder")
	while IFS= read -r other; do
		[ -n "$other" ] || continue
		[ "$(real "$other")" = "$here" ] ||
			fail "there are containers of $project already, which belong to the folder $other. Run this script with that folder."
	done <<EOF
$others
EOF

	if [ "$user" != 0 ]; then
		say "sudo is used for two things: making the folder secrets/hub, which belongs to user 65532,"
		say "and looking whether a password is saved in it. sudo may ask for your own password."
	fi
	saved=no
	if [ -d "$folder/secrets/hub" ]; then
		saved=$(as_root sh -c 'if [ -e "$1" ]; then echo yes; else echo no; fi' sh "$folder/secrets/hub/login") ||
			fail "it could not be seen whether a password is saved."
	fi
	if [ "$saved" = no ] && { [ ! -t 0 ] || [ ! -t 1 ]; }; then
		fail "no password is saved yet, and it can only be typed. Run it in a terminal."
	fi
}

# Downloads a file of this version to a new name.
download() {
	curl -fsSL -o "$2" "$FILES/$1" || fail "$FILES/$1 could not be downloaded."
}

files() {
	step 2 "the two files, compose.yaml and .env"
	mkdir -p -- "$folder" || fail "$folder can't be made."
	cd -P -- "$folder" || fail "$folder can't be entered."
	dir=$PWD
	say "The folder is $dir"

	if [ -e compose.yaml ]; then
		kept="$kept, compose.yaml"
		say "Keeping compose.yaml."
	else
		download compose.yaml compose.yaml.download
		mv compose.yaml.download compose.yaml || fail "compose.yaml can't be written."
	fi

	if [ -e .env ]; then
		kept="$kept, .env"
		say "Keeping .env, with your settings."
	else
		# Under another name until it is complete, so that an .env is never half made.
		download .env.example .env.download
		sed "s/^LOGS_AGGREGATOR_VERSION=.*/LOGS_AGGREGATOR_VERSION=$VERSION/" .env.download >.env.new ||
			fail ".env can't be written."
		grep -qx "LOGS_AGGREGATOR_VERSION=$VERSION" .env.new ||
			fail "the downloaded .env.example has no line that starts LOGS_AGGREGATOR_VERSION=."
		mv .env.new .env || fail ".env can't be written."
		rm -f .env.download
	fi
}

folders() {
	step 3 "the folders for the secrets"
	mkdir -p secrets/agent || fail "secrets/agent can't be made."
	chmod 700 secrets secrets/agent || fail "the mode of the folders in secrets can't be set."
	as_root install -d -m 700 -o 65532 -g 65532 secrets/hub || fail "secrets/hub can't be made."
}

images() {
	step 4 "downloading the images"
	docker compose pull ||
		fail "the images could not be downloaded. If it says denied or unauthorized, see the note in step 4: $GUIDE#4-download-the-images"
}

# The containers of a service: with False its own, with True the one-off ones of "run".
containers() {
	docker ps -a --no-trunc --filter "label=com.docker.compose.project=$project" \
		--filter "label=com.docker.compose.service=$1" --filter "label=com.docker.compose.oneoff=$2" \
		--format "{{.ID}} {{.Command}}"
}

# A run that was cut off at the password question leaves its container behind, still waiting.
remove_unanswered() {
	left=$(containers hub True) || fail "Docker can't list its containers."
	for id in $(printf "%s\n" "$left" | sed -n "s/^\([^ ]*\) .* password -password-file .*/\1/p"); do
		say "Removing the container that an earlier run left at the password question."
		docker rm -f "$id" >/dev/null || fail "the container $id could not be removed."
	done
}

# Docker 29 leaves a container whose start failed, on a taken port for one, with no network,
# and "up" starts that same container. Without it, "up" makes a new one. The store and the
# agent's key are in volumes, which stay.
remove_unconnected() {
	found=$(containers "$1" False) || fail "Docker can't list its containers."
	for id in $(printf '%s\n' "$found" | sed 's/ .*//'); do
		networks=$(docker inspect --format '{{len .NetworkSettings.Networks}}' "$id") ||
			fail "the container $id could not be looked at."
		[ "$networks" = 0 ] || continue
		say "Removing the $1's container, which has no network. A new one is made."
		docker rm -f "$id" >/dev/null || fail "the container $id could not be removed."
	done
}

password() {
	step 5 "the page's password"
	remove_unanswered
	if [ "$saved" = yes ]; then
		kept="$kept, the password"
		say "Keeping the password that is saved."
		return
	fi
	say "Type it twice, at least 12 characters. Nothing shows while you type."
	docker compose run --rm --no-deps hub password -password-file /secrets/login ||
		fail "no password was saved."
}

page_status() {
	curl --noproxy '*' -s -o /dev/null -m 5 -w '%{http_code}' http://127.0.0.1:7071/api/containers || true
}

open_page() {
	fail "the page gives its logs without a password. Stop the hub now with \"docker compose stop hub\" in $dir, and look at compose.yaml."
}

hub() {
	step 6 "starting the hub"
	remove_unconnected hub
	docker compose up -d hub || fail "the hub could not be started. Docker's message is above."
	end=$(($(date +%s) + 60))
	while :; do
		case $(page_status) in
		401) return ;;
		200) open_page ;;
		esac
		if [ "$(date +%s)" -ge "$end" ]; then
			docker compose logs --tail 20 hub || true
			fail "the hub did not answer within 60 seconds. Its last lines are above."
		fi
		sleep 1
	done
}

# Whether the agent has a key. It goes to /dev/null, and is never written or shown.
has_key() {
	docker compose cp agent:/data/agent.key - >/dev/null 2>&1
}

start_both() {
	docker compose up -d || fail "the containers could not be started."
}

# Says why the hub refused the agent, from what the agent said.
refused() {
	say "" >&2
	printf '%s\n' "$1" | grep 'refused this agent' | tail -n 1 >&2
	case $1 in
	*"already has an enrolled agent"*)
		name=$(docker info --format '{{.Name}}') || name=NAME
		say "If the agent lost its key, shut the old one out, in $dir, and run this script again:" >&2
		say "    docker compose exec hub hub revoke \"$name\"" >&2
		;;
	esac
	fail "the hub refused the agent. See \"The agent does not get in\": $GUIDE#the-agent-does-not-get-in"
}

enroll() {
	# The token is good for one hour and one use. The hub writes it straight to a file
	# that only this user can read.
	rm -f secrets/agent/token || fail "the old token file can't be deleted."
	token_made=yes
	(
		umask 077
		docker compose exec -T hub hub token -tls-file hub.pem </dev/null >secrets/agent/token
	) || fail "the hub could not make a join token."
	began=$(docker info --format '{{.SystemTime}}') || fail "Docker does not answer."
	start_both
	say "Waiting for the hub to let the agent in."
	end=$(($(date +%s) + 120))
	while ! has_key; do
		said=$(docker compose logs --no-log-prefix --since "$began" agent 2>&1) || said=
		case $said in
		*"refused this agent"*) refused "$said" ;;
		esac
		if [ "$(date +%s)" -ge "$end" ]; then
			docker compose logs --tail 20 agent || true
			fail "the agent did not get in within 120 seconds. Its last lines are above. See $GUIDE#the-agent-does-not-get-in"
		fi
		sleep 1
	done
}

agent() {
	step 7 "letting the agent in"
	remove_unconnected agent
	container=$(docker compose ps -aq agent) || fail "Docker can't list its containers."
	if [ -z "$container" ]; then
		docker compose create --no-recreate agent || fail "the agent's container could not be made."
	fi
	if has_key; then
		kept="$kept, the agent's key"
		say "Keeping the agent's key."
		start_both
	else
		docker compose stop agent || fail "the agent could not be stopped."
		# It may have saved its key just before it stopped.
		if has_key; then
			start_both
		else
			enroll
		fi
	fi
	rm -f secrets/agent/token || fail "the token file can't be deleted."
}

# Each service's state and how often Docker has started it again.
states() {
	for service in hub agent; do
		container=$(containers "$service" False) || return 1
		docker inspect --format "$service {{.State.Status}} {{.RestartCount}}" "${container%% *}" || return 1
	done
}

verify() {
	step 8 "checking it"
	before=$(states) || fail "a container is missing."
	sleep 5
	after=$(states) || fail "a container is missing."
	for service in hub agent; do
		now=$(printf '%s\n' "$after" | grep "^$service ")
		if [ "$now" != "$(printf '%s\n' "$before" | grep "^$service ")" ] || [ "${now% *}" != "$service running" ]; then
			docker compose logs --tail 20 "$service" || true
			fail "the $service keeps restarting or has stopped. Its last lines, above, say why. See $GUIDE#when-something-is-wrong (\"The agent does not get in\")"
		fi
	done
	case $(page_status) in
	401) ;;
	200) open_page ;;
	*) fail "the page does not answer on 127.0.0.1:7071." ;;
	esac
	docker compose ps || fail "Docker can't list the containers."
}

main() {
	set -eu
	unset CDPATH
	# A variable of the shell would win over the folder's files.
	unset LOGS_AGGREGATOR_VERSION LOGS_AGGREGATOR_MAX_SIZE COMPOSE_FILE

	number=1
	doing=starting
	reported=no
	dir=
	token_made=no
	kept=
	trap on_exit EXIT
	trap 'exit 129' HUP
	trap 'exit 130' INT
	trap 'exit 143' TERM

	check "$@"
	files
	folders
	images
	password
	hub
	agent
	verify

	say ""
	say "logs-aggregator $VERSION runs. The page answers on this server and asks for the password."
	if [ -n "$kept" ]; then
		say "Kept as it was: ${kept#, }."
	fi
	say "Next, bring the page to your phone, with HTTPS. See \"Reach the page from outside\":"
	say "    $GUIDE#reach-the-page-from-outside"
}

main "$@"
