FROM alpine:3.20

RUN addgroup -S appgroup && adduser -S appuser -G appgroup

RUN apk update && apk add --no-cache rtl-sdr

RUN echo 'blacklist dvb_usb_rtl28xxu' > /etc/modprobe.d/raspi-blacklist.conf

#USER appuser

CMD ["rtl_tcp", "-a", "0.0.0.0","-p", "9019"]