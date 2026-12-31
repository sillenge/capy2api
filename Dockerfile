# Run ./build.sh on the Linux host before building this image.
FROM alpine:3.23
RUN apk add --no-cache ca-certificates git
WORKDIR /app
COPY bin/capy-proxy ./bin/capy-proxy
COPY start.sh ./
COPY admin ./admin
ENV HOME=/tmp CAPY_PROXY_BIND=0.0.0.0:8787
EXPOSE 8787
HEALTHCHECK --interval=5s --timeout=3s --retries=5 \
  CMD wget -q -T 2 -O /dev/null http://127.0.0.1:8787/healthz || exit 1
ENTRYPOINT ["./start.sh"]
