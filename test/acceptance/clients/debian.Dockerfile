# Client pins: APT bundled with Ubuntu 27.04 (immutable image).
FROM ubuntu:27.04@sha256:b64697216c22662a1a233b17efe743e2776cc7f2f01dfa708741ecff17e263a1

# Retain the installed client identity in the native image build log.
RUN apt-get --version
