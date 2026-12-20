# Screensnap

A tool for generating screenshots of NTP Pool metrics.

# Usage

```
docker run \
    -p 8000:8000 -p 8001:8001 \
    -e upstream_base=https://www.ntppool.org/ \
    -ti harbor.ntppool.org/ntppool/screensnap
```

Then drive it from some other script that fetches URLs and does
something with the returned PNG.

```
curl http://localhost:8000/image/offset/216.239.35.12 -o out.png
```

Responses:

| Status | Meaning |
|---|---|
| `200` | The PNG of the rendered chart, with `X-Chart-Status: loaded`. |
| `404` | The NTP Pool website doesn't know the server. |
| `502` | The chart didn't render: `X-Chart-Status` is `error` (the chart reported an error) or `timeout` (it was still loading after 12 seconds). No image; sent with `Cache-Control: no-store`. |
| `500` | Any other failure, e.g. Chrome or the page didn't load. |

## Configuration

Environment variables:

| Variable | Default | Meaning |
|---|---|---|
| `upstream_base` | (required) | Base URL of the NTP Pool website to take the charts from, e.g. `https://www.ntppool.org/` |
| `SCREENSNAP_MAX_CONCURRENT` | `0` (no limit) | Maximum number of screenshots taken at the same time. Further requests wait for a free slot. |

Every screenshot runs its own Chrome process. On small hosts, especially
those with a single vCPU, several simultaneous screenshots starve each
other of CPU, and all of them can run into the timeout. Set
`SCREENSNAP_MAX_CONCURRENT` to `1` or `2` on such hosts. Queued requests
take correspondingly longer to answer, so make sure the timeout of
whatever calls screensnap allows for that.

An invalid value (anything other than `0` or a positive integer) makes
screensnap exit at startup with exit code 2.

### Running without a trace collector

screensnap sends OpenTelemetry traces. By default they go to an OTLP
collector at `localhost:4318`. Without a collector, the log fills with
lines like:

```
traces export: Post "https://localhost:4318/v1/traces": dial tcp [::1]:4318: connect: connection refused
```

These are harmless. To turn trace export off, set:

```
-e OTEL_TRACES_EXPORTER=none
```

To send traces to a collector elsewhere, use the standard OpenTelemetry
variables instead, e.g. `OTEL_EXPORTER_OTLP_ENDPOINT`.
