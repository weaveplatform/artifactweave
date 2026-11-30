# Client pins: Dart/pub 3.14.1.
FROM dart:3.14.1@sha256:03af67a8d531455f8389a37a5cc58db468406d85e4cbb14d320aa4dabb030c70
COPY dart-entrypoint.sh /usr/local/bin/artifactweave-dart
RUN chmod 0755 /usr/local/bin/artifactweave-dart

# Retain the installed client identity in the native image build log.
RUN dart --version
