# Client pins: APT bundled with Ubuntu 27.04 (immutable image).
FROM ubuntu:27.04@sha256:158da66495647cbf4d8b6d341dcb76e7d85f97baa4e3e86712817d50692d392c

# Retain the installed client identity in the native image build log.
RUN apt-get --version
