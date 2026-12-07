# Client pins: apk-tools bundled with Alpine 3.25 (immutable image).
FROM alpine:3.25@sha256:69447917796609cfd4bc55d0e4989e311549510ca3c5ee4eb768e25dce5f78bc

# Retain the installed client identity in the native image build log.
RUN apk --version
