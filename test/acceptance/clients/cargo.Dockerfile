# Client pins: Cargo/Rust 1.100.1.
FROM rust:1.100.1@sha256:df62ac7989cb1de3fe91497ed50fdb5148534baafcb75bdabef0a5f7b965f7a2

# Retain the installed client identity in the native image build log.
RUN cargo --version && rustc --version
