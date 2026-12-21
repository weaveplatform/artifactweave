# Client pins: apk-tools bundled with Alpine 3.25 (immutable image).
FROM alpine:3.25@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e

# Retain the installed client identity in the native image build log.
RUN apk --version
