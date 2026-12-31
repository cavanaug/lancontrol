FROM golang:1.26-bookworm AS build
WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download
COPY cmd/lanctl-snmpd ./cmd/lanctl-snmpd
COPY internal ./internal
COPY schemas ./schemas
COPY third_party ./third_party
COPY LICENSE ./
COPY scripts/package-binary.sh ./scripts/
RUN CGO_ENABLED=0 go build -mod=readonly -trimpath -ldflags="-s -w" \
      -o /out/lanctl-snmpd ./cmd/lanctl-snmpd \
    && bash scripts/package-binary.sh /out/lanctl-snmpd /tmp/snmpd.tar.gz lanctl-snmpd \
    && tar -xzf /tmp/snmpd.tar.gz -C /out LICENSE THIRD-PARTY-NOTICES.txt

FROM debian:bookworm-slim
RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates openssh-client \
    && rm -rf /var/lib/apt/lists/* \
    && useradd --system --uid 10001 --user-group --create-home lanctl-snmpd \
    && install -d -m 0700 -o lanctl-snmpd -g lanctl-snmpd /var/lib/lanctl-snmpd

COPY --from=build /out/lanctl-snmpd /usr/local/bin/lanctl-snmpd
COPY --from=build /out/LICENSE /out/THIRD-PARTY-NOTICES.txt /usr/share/doc/lanctl-snmpd/
USER lanctl-snmpd
ENV HOME=/home/lanctl-snmpd
ENTRYPOINT ["/usr/local/bin/lanctl-snmpd"]
CMD ["--config", "/etc/lanctl-snmpd/snmpd.json"]
