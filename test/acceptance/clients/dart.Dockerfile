# Client pins: Dart/pub 3.14.4.
FROM dart:3.14.4@sha256:a13cce24105ed39b6d44637815dada6c8ac9e8cb977f91597a18c28ed6c7efd8
COPY dart-entrypoint.sh /usr/local/bin/artifactweave-dart
RUN chmod 0755 /usr/local/bin/artifactweave-dart

# Retain the installed client identity in the native image build log.
RUN dart --version
