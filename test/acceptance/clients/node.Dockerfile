# Client pins: Node 26.15.1, bundled npm.
# The current npm client for the acceptance features (decision 0015): the
# newest Node with its bundled npm. Pinned by digest; Dependabot's docker
# entry moves it. The job builds it as artifactweave-accept-node and runs it
# with --network host, so npm reaches the binary on 127.0.0.1.
FROM node:26.15.1-bookworm-slim@sha256:91800df00693b328158b9ed5ed77eb28d63afdba500fed37789eed57dc17e214
