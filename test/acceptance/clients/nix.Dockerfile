# Client pins: Nix 2.36.1.
FROM nixos/nix:2.36.1@sha256:c6d705b3a31501522d4492c4c136d785618a593ea0f30a6be1cbf3e5d8e0fc90
RUN nix --version | grep -F '2.36.1'
