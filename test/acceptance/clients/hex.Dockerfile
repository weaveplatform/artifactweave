# Client pins: Hex 2.6.0; Elixir 1.20.5; OTP 29.2.1.
# The image digest pins the Elixir, Erlang/OTP and Alpine runtime and mix;
# Hex is pinned separately because it ships as an archive. Dependabot cannot
# list hexpm/elixir's tags, so deps-refresh.yml moves this base with
# tools/depsync/hex_image.py.
FROM hexpm/elixir:1.20.5-erlang-29.2.1-alpine-3.25.1@sha256:9bca0fa8815d98b0c91341a85d267c46583c23d0e207d3f1d2264c5f2414cc1b
ENV MIX_ARCHIVES=/usr/local/share/mix/archives
RUN mix local.hex 2.6.0 --force

# Retain the installed client identity in the native image build log.
RUN HEX_OFFLINE=1 mix hex.info
