# Client pins: Dart/pub 3.14.3.
FROM dart:3.14.3@sha256:31b42c0bb0560957418577584c6f4d58f18dd418732a44e44e37b87799e67222
COPY dart-entrypoint.sh /usr/local/bin/artifactweave-dart
RUN chmod 0755 /usr/local/bin/artifactweave-dart

# Retain the installed client identity in the native image build log.
RUN dart --version
