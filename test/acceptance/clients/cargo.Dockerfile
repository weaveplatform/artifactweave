# Client pins: Cargo/Rust 1.100.1.
FROM rust:1.100.1@sha256:d8efef4176c256ac3b3a94cb964ce570e37906df5a818b4e8a0993a886b5932f

# Retain the installed client identity in the native image build log.
RUN cargo --version && rustc --version
