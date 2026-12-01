# Client pins: IntelliJ IDEA 2026.2.4.
# Both vendor archives are verified with JetBrains' published SHA-256.
FROM ubuntu:26.10@sha256:29ac5e68db830ab61b7d77c1ffdb78c73f0631de88a5d77bf4399868f64f38dd

COPY ubuntu-mirrors.sh /usr/local/bin/ubuntu-mirrors
RUN ubuntu-mirrors

RUN apt-get update && apt-get install -y --no-install-recommends \
    ca-certificates curl libgtk-3-0 libxtst6 \
    && rm -rf /var/lib/apt/lists/*

# download.jetbrains.com is the archives' one source, so fetch-pinned goes
# through it in spaced rounds, which outlast a passing fault (#2110).
COPY fetch-pinned.sh /usr/local/bin/fetch-pinned
ARG TARGETARCH
RUN case "$TARGETARCH" in \
      amd64) archive=idea-2026.2.4.tar.gz; \
        sha256=cc6b29ddb82c7dcc656d5c728cefb2c917ac767eb4b8368f1208732846fbb5bd ;; \
      arm64) archive=idea-2026.2.4-aarch64.tar.gz; \
        sha256=158b97dfbc3a88075fa14fcf5f9f2c17b339f4527e4245b3a33caf18050c2ae2 ;; \
      *) exit 1 ;; \
    esac \
    && FETCH_PINNED_ROUNDS=3 fetch-pinned "$sha256" /tmp/idea.tar.gz "https://download.jetbrains.com/idea/$archive" \
    && mkdir -p /opt/idea \
    && tar -xzf /tmp/idea.tar.gz -C /opt/idea --strip-components=1 \
    && rm /tmp/idea.tar.gz

ENV PATH="/opt/idea/bin:${PATH}"

# Retain the installed client identity in the native image build log.
RUN grep -E '^  "(name|version|buildNumber)"[[:space:]]*:' /opt/idea/product-info.json
