# Client pins: R 4.6.2.
FROM r-base:4.6.2@sha256:f5160a355151f6970a71a8c21a86fce16ad01330b95e64a7b1e60b5c0f44560f

RUN Rscript -e 'stopifnot(as.character(getRversion()) == "4.6.2")'

# Retain the installed client identity in the native image build log.
RUN R --version
