# Client pins: Cargo/Rust 1.100.0.
FROM rust:1.100.0@sha256:e84068000361bf3d4a5ba2b7647f62893528b1eb9f847d7a23b493f5ce8ea254

# Retain the installed client identity in the native image build log.
RUN cargo --version && rustc --version
