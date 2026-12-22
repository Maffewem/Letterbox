# syntax=docker/dockerfile:1
# Letterbox: one static binary + poppler (PDF text/thumbnails) + tesseract (OCR).
FROM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /letterbox .

FROM alpine:3.21
RUN apk add --no-cache poppler-utils libheif-tools tesseract-ocr tesseract-ocr-data-eng ca-certificates \
 && adduser -D -u 1000 app && mkdir /data && chown app /data
COPY --from=build /letterbox /usr/local/bin/letterbox
ENV UKDOCS_DATA=/data UKDOCS_WATCH=1 UKDOCS_ADDR=:8000
USER app
VOLUME /data
EXPOSE 8000
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
  CMD wget -qO- http://127.0.0.1:8000/healthz >/dev/null || exit 1
ENTRYPOINT ["letterbox"]
