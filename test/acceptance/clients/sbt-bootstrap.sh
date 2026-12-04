#!/bin/sh
# Warm sbt and its build tools in the image's empty bootstrap project.
set -eu

sbt=$1
boot=$2
cache=$3
central=repo1.maven.org
mirror=maven-central.storage-download.googleapis.com
repositories=$(mktemp)
trap 'rm -f "$repositories"' EXIT

# The default sbt release repository redirects to the same rate-limited host.
# Give each round one source so a stalled Central request cannot consume the
# mirror round. Keep the deadlines and pauses from #2139.
for attempt in "$central:20" "$mirror:40" "$central:0"; do
	host=${attempt%:*}
	pause=${attempt##*:}
	printf '[repositories]\nbootstrap-central: https://%s/maven2/\n' "$host" >"$repositories"
	echo "sbt bootstrap using $host" >&2
	if COURSIER_CACHE="$cache" timeout -k 15 180 "$sbt" --server -batch \
		"-Dsbt.boot.directory=$boot" "-Dsbt.repository.config=$repositories" \
		-Dsbt.override.build.repos=true \
		-Dsun.net.client.defaultConnectTimeout=15000 -Dsun.net.client.defaultReadTimeout=30000 \
		about; then
		# Recipe runs retain Maven Central and copy this cache into fresh
		# homes. Coursier keys files by URL, so seed the canonical path with
		# the equivalent bytes resolved by the mirror in this empty build.
		mirror_cache="$cache/https/$mirror/maven2"
		if [ "$host" = "$mirror" ] && [ -d "$mirror_cache" ]; then
			central_cache="$cache/https/$central/maven2"
			mkdir -p "$central_cache"
			# Cached download errors apply only to the host that returned them.
			find "$mirror_cache" -type f -name '.*.error' -delete
			cp -a "$mirror_cache/." "$central_cache/"
		fi
		exit 0
	fi
	if [ "$pause" = 0 ]; then
		echo "sbt bootstrap failed after three attempts using $central and $mirror" >&2
		exit 1
	fi
	echo "sbt bootstrap failed on $host; trying again in ${pause}s" >&2
	sleep "$pause"
done
