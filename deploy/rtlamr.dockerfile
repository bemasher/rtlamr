FROM golang:1.22-alpine3.20 AS go-builder

RUN addgroup -S appgroup && adduser -S appuser -G appgroup
USER appuser

WORKDIR /usr/src
COPY projects/rtlamr .
RUN go build .

FROM alpine:3.20

RUN addgroup -S appgroup && adduser -S appuser -G appgroup
RUN mkdir -p certs && chown -R appuser:appgroup certs
USER appuser

COPY --chown=appuser:appgroup --chmod=400 certs/ca_multi.crt certs/ca.crt
COPY --chown=appuser:appgroup --chmod=400 certs/MQTT.Client.rtlamr_041226.crt certs/client.crt
COPY --chown=appuser:appgroup --chmod=400 certs/MQTT.Client.rtlamr_041226.key certs/client.key

COPY --from=go-builder /usr/src/rtlamr /usr/bin/

CMD ["rtlamr", "-server", "172.20.0.19:9019", "-msgtype", "r900,scm+", "-format", "json", "-filterid", "75392907,1562656998", "-unique", "true"]
#CMD ["rtlamr", "-server", "172.20.0.19:9019", "-msgtype", "all", "-format", "json"]
#CMD ["tail", "-f","/dev/null"]