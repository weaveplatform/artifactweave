# Client pins: R 4.6.2.
FROM r-base:4.6.2@sha256:5e9d21c92dc45630f439aa9931212387d0852227bcfbd1615b10286c4552d12d

RUN Rscript -e 'stopifnot(as.character(getRversion()) == "4.6.2")'

# Retain the installed client identity in the native image build log.
RUN R --version
