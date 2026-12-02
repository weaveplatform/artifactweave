# Client pins: sbt 2.0.12; Eclipse Temurin 27.
# Keep tool bootstrap artifacts apart from the fresh dependency caches used
# by each recipe invocation; no project artifact is baked into this image.
FROM maven:3.10.0-eclipse-temurin-27@sha256:a83dca2f65c72ace081f55a63231adbd6d88741caa4fdc68f7d5c9e450d1070c

# Nothing but sbt's GitHub release serves this tarball (#2110): SDKMAN serves
# the release's zip, the TUNA, USTC, BFSU and NJU GitHub-release mirrors do not
# carry sbt, SJTUG's only redirects to GitHub, and no distribution distfiles
# mirror or tarballs.nixos.org holds it. With one source, fetch-pinned goes
# through it in spaced rounds, which outlast GitHub's passing release faults.
#
# The bootstrap then resolves sbt itself and the build's dependencies from
# Maven Central, which has answered CI with 429 for a few seconds at a time
# (#2110). It runs again after 20 and then 40 seconds, keeping what the
# coursier cache already holds. A second repository is not added: the recipe
# runs copy this cache and resolve against Maven Central's URLs, so files
# cached under a mirror's URLs would not be found there.
#
# A Maven Central download that stalls instead held the first attempt until
# the job was cancelled, so the next round never ran (#2139). Each attempt now
# ends after 180 seconds, about ten times a normal bootstrap (17 s in CI),
# and the JVM's URL connections, which the launcher's and the build's coursier
# both use, give up on a connect after 15 seconds and on a read that brings
# nothing for 30, matching fetch-pinned's limits. The read limit lets coursier
# give up on a stalled file and try it again within the attempt, but coursier
# keeps retrying a host that stays silent, so only timeout ends the attempt
# (both seen against a proxy that never answers). The three bounded attempts
# and their pauses fit the JVM job's budget in quality-gate.yml.
COPY fetch-pinned.sh /usr/local/bin/fetch-pinned
RUN FETCH_PINNED_ROUNDS=3 fetch-pinned a797e1d940260c9d6e8a0a434ff8fc3247c1b711d2cf302bae62ae243293fe55 /tmp/sbt.tgz \
      https://github.com/sbt/sbt/releases/download/v2.0.12/sbt-2.0.12.tgz \
    && tar -xzf /tmp/sbt.tgz -C /opt \
    && rm /tmp/sbt.tgz \
    && mkdir -p /tmp/bootstrap/project \
    && printf 'sbt.version=2.0.12\n' > /tmp/bootstrap/project/build.properties \
    && printf 'name := "bootstrap"\n' > /tmp/bootstrap/build.sbt \
    && cd /tmp/bootstrap \
    && for pause in 20 40 end; do \
      COURSIER_CACHE=/opt/sbt-bootstrap-cache timeout -k 15 180 /opt/sbt/bin/sbt --server -batch \
        -Dsbt.boot.directory=/opt/sbt-boot \
        -Dsun.net.client.defaultConnectTimeout=15000 -Dsun.net.client.defaultReadTimeout=30000 \
        about && break; \
      [ "$pause" != end ] || exit 1; \
      echo "sbt bootstrap failed; trying again in ${pause}s" >&2; \
      sleep "$pause"; \
    done \
    && chmod -R a+rwX /opt/sbt-boot \
    && chmod -R a+rX /opt/sbt-bootstrap-cache \
    && rm -rf /tmp/bootstrap

# The bootstrap runs as root; test containers run as the host UID and must
# create their own launcher sockets rather than reuse root-owned scratch data.
RUN rm -rf /tmp/.sbt

ENV PATH="/opt/sbt/bin:${PATH}"
