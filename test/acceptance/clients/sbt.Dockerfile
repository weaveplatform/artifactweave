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
COPY fetch-pinned.sh /usr/local/bin/fetch-pinned
COPY sbt-bootstrap.sh /usr/local/bin/sbt-bootstrap
RUN FETCH_PINNED_ROUNDS=3 fetch-pinned a797e1d940260c9d6e8a0a434ff8fc3247c1b711d2cf302bae62ae243293fe55 /tmp/sbt.tgz \
      https://github.com/sbt/sbt/releases/download/v2.0.12/sbt-2.0.12.tgz \
    && tar -xzf /tmp/sbt.tgz -C /opt \
    && rm /tmp/sbt.tgz \
    && mkdir -p /tmp/bootstrap/project \
    && printf 'sbt.version=2.0.12\n' > /tmp/bootstrap/project/build.properties \
    && printf 'name := "bootstrap"\n' > /tmp/bootstrap/build.sbt \
    && cd /tmp/bootstrap \
    && sh /usr/local/bin/sbt-bootstrap /opt/sbt/bin/sbt /opt/sbt-boot /opt/sbt-bootstrap-cache \
    && chmod -R a+rwX /opt/sbt-boot \
    && chmod -R a+rX /opt/sbt-bootstrap-cache \
    && rm -rf /tmp/bootstrap

# The bootstrap runs as root; test containers run as the host UID and must
# create their own launcher sockets rather than reuse root-owned scratch data.
RUN rm -rf /tmp/.sbt

ENV PATH="/opt/sbt/bin:${PATH}"
