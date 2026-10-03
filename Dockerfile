FROM golang:1.24-bookworm AS build

ADD . /src

WORKDIR /src

# dependencies are vendored by CI (go mod vendor) before the docker build
RUN go build -mod=vendor -v

RUN ls -la

# check debian version with
#   docker run --rm -ti --entrypoint /bin/bash chromedp/headless-shell:140.0.7312.0
FROM chromedp/headless-shell:140.0.7312.0

RUN apt-get clean; apt-get update; apt install -y dumb-init procps

WORKDIR /app
COPY --from=build /src/screensnap /app/screensnap

# in debian bookworm, use --comment instead of --gecos
RUN adduser --disabled-password --gecos "" chromedp

USER chromedp

ENTRYPOINT ["dumb-init", "--"]
CMD ["/app/screensnap"]
