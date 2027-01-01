# Client pins: Cargo/Rust 1.100.1.
FROM rust:1.101.0@sha256:5acc77a1b13f4770295cabb9bec92ad15fea1f773af2e468a26af954b2fb31be

# Retain the installed client identity in the native image build log.
RUN cargo --version && rustc --version
