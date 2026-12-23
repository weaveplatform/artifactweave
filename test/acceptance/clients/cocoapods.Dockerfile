# Client pins: CocoaPods 1.17.0; Ruby 4.0.10.
FROM ruby:4.0.10-slim@sha256:eaecebca63205af55a09292294e4d2421c20b07ae5ee7192ae6a9c3f7aff07f5

RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates curl git rsync unzip \
    && rm -rf /var/lib/apt/lists/* \
    && gem install cocoapods -v 1.17.0 --no-document

ENV COCOAPODS_DISABLE_STATS=true

# Retain the installed client identity in the native image build log.
RUN pod --allow-root --version
