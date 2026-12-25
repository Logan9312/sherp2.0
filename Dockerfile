# syntax=docker/dockerfile:1.29
FROM debian:trixie-slim AS build

RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates clang curl git libc6-dev lld \
    && rm -rf /var/lib/apt/lists/*

RUN curl -fsSL -o /tmp/install.sh https://raw.githubusercontent.com/anomalyco/blood/0d07ddcf89721ce27cff19f8a346029fc0f28937/tools/install/install.sh \
    && sh /tmp/install.sh --version 0.0.22
ENV PATH="/root/.blood/bin:${PATH}"

WORKDIR /src
COPY sqlite/fetch.sh sqlite/
RUN ./sqlite/fetch.sh
COPY . .
RUN blood pkg fetch && blood build sherp.main --opt 3 --lto full -o bin/sherp

FROM debian:trixie-slim

RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates \
    && rm -rf /var/lib/apt/lists/*

WORKDIR /app
COPY data data
COPY attachments attachments
COPY --from=build /src/bin/sherp /usr/local/bin/sherp

CMD ["sherp"]
