FROM golang:1.27-trixie AS build

ADD . /src

WORKDIR /src

# dependencies are vendored by CI (go mod vendor) before the docker build
RUN go build -mod=vendor -v

RUN ls -la

# check debian version with
#   docker run --rm -ti --entrypoint /bin/bash chromedp/headless-shell:155.0.8059.26
FROM chromedp/headless-shell:155.0.8059.26

RUN apt-get clean; apt-get update; apt install -y dumb-init procps

WORKDIR /app
COPY --from=build /src/screensnap /app/screensnap

RUN useradd --create-home chromedp

USER chromedp

ENTRYPOINT ["dumb-init", "--"]
CMD ["/app/screensnap"]
