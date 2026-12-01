#!/bin/sh
# fetch-pinned DIGEST FILE SOURCE... writes FILE from the first SOURCE whose
# bytes match DIGEST, a SHA-256, or a SHA-512 where that is the digest upstream
# publishes.
#
# Every SOURCE after the first is a second source for the same bytes, so one
# host being down does not fail a CI build (#1321, #1322). The digest is
# checked for whichever source answers, so a second source can never change
# what runs, and a source that answers with other bytes is passed over like
# one that does not answer. Each source is retried on any failure, four times
# three seconds apart, before the next is tried: GitHub answers a passing
# fault with codes such as 618, which plain --retry (timeouts, 408, 429 and
# 5xx only) never retries (#2063). The bound keeps a host that is down to
# about a quarter of a minute, and the stall limit ends each try on a host
# that accepts the connection but sends nothing. When every source is down
# the build fails, which the maintainer accepts.
#
# FETCH_PINNED_ROUNDS (default 1) is how many times the whole list is gone
# through, pausing FETCH_PINNED_ROUND_DELAY seconds (default 20) times the
# round number between rounds. A caller whose download has one source sets
# it, because the quarter of a minute above is shorter than the release-host
# faults that have failed CI: GitHub answered 500 to five tries across twelve
# seconds for a provider zip nothing else serves. Callers with a second
# source leave it at 1, since their next source is the better retry.
#
# A SOURCE is a URL, or "URL via HOST": the same URL fetched through HOST,
# which curl connects to while it still sends, and checks the certificate
# for, the URL's own host name. That is for a download host whose name a
# traffic manager hands to more than one delivery network: naming each
# network makes it a second source, though the origin behind them is one
# (#1603).
#
# The client images COPY it from their build context, test/acceptance/clients,
# and the AI editor assets action runs it from the checkout, which is why it
# lives here and not under .github.
set -u

usage() {
	echo "usage: fetch-pinned DIGEST FILE SOURCE..." >&2
	exit 2
}

[ $# -ge 3 ] || usage
digest=$1
file=$2
shift 2
case $digest in
*[!0-9a-f]*) usage ;;
esac
case ${#digest} in
64) check=sha256sum ;;
128) check=sha512sum ;;
*) usage ;;
esac

rounds=${FETCH_PINNED_ROUNDS:-1}
pause=${FETCH_PINNED_ROUND_DELAY:-20}
case $rounds$pause in
*[!0-9]*) usage ;;
esac
[ "$rounds" -ge 1 ] || usage

round=1
while :; do
	for source; do
		url=${source%% via *}
		route=
		if [ "$url" != "$source" ]; then
			# Only the URL's own host goes through HOST, so a redirect to another
			# host keeps its usual route.
			host=${url#*://}
			host=${host%%[/:?#]*}
			route=$host::${source##* via }:
		fi
		if curl -fsSL --connect-timeout 15 --retry 4 --retry-all-errors --retry-delay 3 \
			--speed-limit 1024 --speed-time 30 ${route:+--connect-to "$route"} \
			-o "$file" "$url" &&
			echo "$digest  $file" | "$check" -c -; then
			echo "fetch-pinned: $file from $source"
			exit 0
		fi
		echo "fetch-pinned: $source gave no file with the pinned digest" >&2
	done
	[ "$round" -lt "$rounds" ] || break
	echo "fetch-pinned: round $round of $rounds gave nothing; trying again in $((pause * round))s" >&2
	sleep $((pause * round))
	round=$((round + 1))
done
rm -f "$file"
echo "fetch-pinned: no source gave $file with its pinned digest" >&2
exit 1
