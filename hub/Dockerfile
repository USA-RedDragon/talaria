FROM alpine:3.25.0@sha256:69447917796609cfd4bc55d0e4989e311549510ca3c5ee4eb768e25dce5f78bc

# poppler-utils reads attached PDFs; the URW fonts stand in for the 14
# standard PDF fonts, which PDFs often do not embed.
RUN apk add --no-cache poppler-utils font-urw-base35

ARG TARGETPLATFORM
COPY $TARGETPLATFORM/talaria-hub /
USER 65534:65534
EXPOSE 8080
ENTRYPOINT ["/talaria-hub"]
