# Client pins: CocoaPods 1.17.0; Ruby 4.0.10.
FROM ruby:4.1.0-slim@sha256:3f3a5326879d9881702b780805a42d9b2865ba103564f66a60c7eb8adcfeac6a

RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates curl git rsync unzip \
    && rm -rf /var/lib/apt/lists/* \
    && gem install cocoapods -v 1.17.0 --no-document

ENV COCOAPODS_DISABLE_STATS=true

# Retain the installed client identity in the native image build log.
RUN pod --allow-root --version
