# Client pins: Git LFS 3.8.1.
FROM ubuntu:27.04@sha256:158da66495647cbf4d8b6d341dcb76e7d85f97baa4e3e86712817d50692d392c

COPY ubuntu-mirrors.sh /usr/local/bin/ubuntu-mirrors
RUN ubuntu-mirrors

RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates curl git \
    && rm -rf /var/lib/apt/lists/*

# When GitHub's release download does not answer, the tarball comes from
# Tsinghua University's TUNA mirror of Git LFS's GitHub releases, the same
# bytes (#2037). TUNA keeps only the latest few releases, so after a bump
# check that it holds the new one; until it does, the build has one source.
COPY fetch-pinned.sh /usr/local/bin/fetch-pinned
ARG TARGETARCH
RUN case "$TARGETARCH" in \
      amd64) archive=git-lfs-linux-amd64-v3.8.1.tar.gz; sha256=e72cf723a4a660438862282e8aecf3885fc8123e88bfcad534cf6b941a354b75 ;; \
      arm64) archive=git-lfs-linux-arm64-v3.8.1.tar.gz; sha256=67895dd77b63329796bc5efdd47b57f218e1f7b98717ebaf936a8238dbcaec0f ;; \
      *) exit 1 ;; \
    esac \
    && fetch-pinned "$sha256" /tmp/git-lfs.tar.gz \
      "https://github.com/git-lfs/git-lfs/releases/download/v3.8.1/$archive" \
      "https://mirrors.tuna.tsinghua.edu.cn/github-release/git-lfs/git-lfs/v3.8.1/$archive" \
    && mkdir -p /opt/git-lfs \
    && tar -xzf /tmp/git-lfs.tar.gz -C /opt/git-lfs --strip-components=1 \
    && install /opt/git-lfs/git-lfs /usr/local/bin/git-lfs \
    && rm -rf /tmp/git-lfs.tar.gz /opt/git-lfs \
    && git lfs version
