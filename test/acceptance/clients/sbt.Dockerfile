# Client pins: sbt 2.0.12; Eclipse Temurin 27.
# Keep tool bootstrap artifacts apart from the fresh dependency caches used
# by each recipe invocation; no project artifact is baked into this image.
FROM maven:3.10.0-eclipse-temurin-27@sha256:a83dca2f65c72ace081f55a63231adbd6d88741caa4fdc68f7d5c9e450d1070c

RUN curl -fsSL --retry 4 --retry-all-errors --retry-delay 3 --connect-timeout 15 --max-time 300 \
      https://github.com/sbt/sbt/releases/download/v2.0.12/sbt-2.0.12.tgz -o /tmp/sbt.tgz \
    && echo 'a797e1d940260c9d6e8a0a434ff8fc3247c1b711d2cf302bae62ae243293fe55  /tmp/sbt.tgz' | sha256sum -c - \
    && tar -xzf /tmp/sbt.tgz -C /opt \
    && rm /tmp/sbt.tgz \
    && mkdir -p /tmp/bootstrap/project \
    && printf 'sbt.version=2.0.12\n' > /tmp/bootstrap/project/build.properties \
    && printf 'name := "bootstrap"\n' > /tmp/bootstrap/build.sbt \
    && cd /tmp/bootstrap \
    && COURSIER_CACHE=/opt/sbt-bootstrap-cache /opt/sbt/bin/sbt --server -batch -Dsbt.boot.directory=/opt/sbt-boot about \
    && chmod -R a+rwX /opt/sbt-boot \
    && chmod -R a+rX /opt/sbt-bootstrap-cache \
    && rm -rf /tmp/bootstrap

# The bootstrap runs as root; test containers run as the host UID and must
# create their own launcher sockets rather than reuse root-owned scratch data.
RUN rm -rf /tmp/.sbt

ENV PATH="/opt/sbt/bin:${PATH}"
