# Client pins: CocoaPods 1.17.0; Ruby 4.0.10.
FROM ruby:4.0.10-slim@sha256:ccc3afdcf3fdf474e7faea6b82ee071e5744c1c045bbf126cc9ecd407f8ce0df

RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates curl git rsync unzip \
    && rm -rf /var/lib/apt/lists/* \
    && gem install cocoapods -v 1.17.0 --no-document

ENV COCOAPODS_DISABLE_STATS=true

# Retain the installed client identity in the native image build log.
RUN pod --allow-root --version
