FROM golang:1.26-bookworm AS build
WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download
COPY cmd/switchctl-snmpd ./cmd/switchctl-snmpd
COPY internal ./internal
COPY third_party ./third_party
COPY LICENSE ./
COPY scripts/package-binary.sh ./scripts/
RUN CGO_ENABLED=0 go build -mod=readonly -trimpath -ldflags="-s -w" \
      -o /out/switchctl-snmpd ./cmd/switchctl-snmpd \
    && bash scripts/package-binary.sh /out/switchctl-snmpd /tmp/snmpd.tar.gz switchctl-snmpd \
    && tar -xzf /tmp/snmpd.tar.gz -C /out LICENSE THIRD-PARTY-NOTICES.txt

FROM debian:bookworm-slim
RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates openssh-client \
    && rm -rf /var/lib/apt/lists/* \
    && useradd --system --uid 10001 --user-group --create-home switchctl-snmpd \
    && install -d -m 0700 -o switchctl-snmpd -g switchctl-snmpd /var/lib/switchctl-snmpd

COPY --from=build /out/switchctl-snmpd /usr/local/bin/switchctl-snmpd
COPY --from=build /out/LICENSE /out/THIRD-PARTY-NOTICES.txt /usr/share/doc/switchctl-snmpd/
USER switchctl-snmpd
ENV HOME=/home/switchctl-snmpd
ENTRYPOINT ["/usr/local/bin/switchctl-snmpd"]
CMD ["--config", "/etc/switchctl-snmpd/snmpd.json"]
