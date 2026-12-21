# Run ./build.sh on the Linux host before building this image.
FROM alpine:3.23
RUN apk add --no-cache ca-certificates git
WORKDIR /app
RUN echo '{"host":"0.0.0.0","port":8787}' > config.json
COPY bin/capy-proxy ./bin/capy-proxy
COPY admin ./admin
COPY models.json start.sh ./
ENV HOME=/tmp
EXPOSE 8787
HEALTHCHECK --interval=5s --timeout=3s --retries=5 \
  CMD wget -q -T 2 -O /dev/null http://127.0.0.1:8787/admin || exit 1
ENTRYPOINT ["./start.sh"]
