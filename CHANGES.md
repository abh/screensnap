# Changes

## v1.4.0

### Upgrade notes

- A chart that doesn't load now gets a `502` response with no image,
  instead of a `200` with a picture of the loading spinner or the error
  message. `X-Chart-Status` says why (`error` or `timeout`), and the
  response has `Cache-Control: no-store`. Check the status code before
  using the image.
- `NETWORK_IDLE_DURATION` and `LOADING_TIMEOUT` are gone and are now
  ignored. Screensnap waits for the chart itself to render, for up to
  12 seconds, instead of waiting for network activity to stop.
- A screenshot can take up to 25 seconds, up from 15. Make sure the
  timeout of whatever calls screensnap allows for that.

### Features

- `SCREENSNAP_MAX_CONCURRENT` limits how many screenshots are taken at
  the same time; further requests wait for a free slot. The default,
  `0`, means no limit. An invalid value makes screensnap exit at startup
  with exit code 2.
- Successful responses have an `X-Chart-Status: loaded` header.

### Fixes

- Fix: screenshots often showed "Loading chart..." instead of the graph.
  Screensnap now waits until the chart on the NTP Pool website has
  rendered. (thanks Joachim Kroß,
  [#1](https://github.com/abh/screensnap/pull/1))
- Fix: when a client disconnects, screensnap stops its Chrome right away
  instead of letting it run until the timeout.
- Fix: screensnap no longer keeps an unused Chrome running from startup.
