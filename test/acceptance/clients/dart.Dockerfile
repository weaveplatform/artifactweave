# Client pins: Dart/pub 3.14.4.
FROM dart:3.14.4@sha256:d8305614715c7638d847ad57904cd96e4f407363b5cd11984010ec66ab8e0f47
COPY dart-entrypoint.sh /usr/local/bin/artifactweave-dart
RUN chmod 0755 /usr/local/bin/artifactweave-dart

# Retain the installed client identity in the native image build log.
RUN dart --version
