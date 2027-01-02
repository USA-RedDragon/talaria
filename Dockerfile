FROM scratch

# this pulls directly from the upstream image, which already has ca-certificates:
COPY --from=alpine:latest@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/

ARG TARGETPLATFORM
COPY $TARGETPLATFORM/talaria /
ENV TALARIA_UPDATE_AUTO=false
USER 65534:65534
EXPOSE 9130
ENTRYPOINT ["/talaria"]
