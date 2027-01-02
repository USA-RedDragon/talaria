FROM mirror.gcr.io/library/alpine:3.25.1@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e

# poppler-utils reads attached PDFs; the URW fonts stand in for the 14
# standard PDF fonts, which PDFs often do not embed.
RUN apk upgrade --no-cache \
 && apk add --no-cache poppler-utils font-urw-base35

ARG TARGETPLATFORM
COPY $TARGETPLATFORM/talaria-hub /
USER 65534:65534
EXPOSE 8080
ENTRYPOINT ["/talaria-hub"]
