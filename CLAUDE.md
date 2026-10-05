# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## Project Overview

Screensnap is a web service that generates PNG screenshots of NTP Pool server metrics. It uses Chrome headless browser via chromedp to capture screenshots of charts and graphs for monitoring purposes.

## Architecture

- **main.go**: Server setup with Echo HTTP framework, tracing, health checks, and metrics server
- **handler.go**: Core screenshot functionality using chromedp to capture specific DOM elements. Uses network idle detection and graph element validation for reliable page loading detection.
- **pdf/**: Contains example PDF generation code (not used in main service)

The service runs three servers concurrently:
- Port 8000: Main API server (screenshot endpoints)
- Port 8001: Metrics server (Prometheus)
- Port 8002: Health check server

## Key Dependencies

- Echo v4 for HTTP server
- chromedp for browser automation
- OpenTelemetry for tracing and observability
- go.ntppool.org/common for shared utilities (logging, tracing, health)

## Development Commands

### Building and Testing
```bash
go mod vendor        # Download dependencies
go test -v          # Run tests
go build            # Build binary
```

### Running Locally
```bash
# Set required environment variable
export upstream_base=https://www.ntppool.org/

# Run the service
./screensnap
# or
go run .
```

### Docker
```bash
go mod vendor
docker build -t screensnap .
docker run -p 8000:8000 -p 8001:8001 -e upstream_base=https://www.ntppool.org/ screensnap
```

## API Endpoints

- `GET /image/offset/:ip` - Generate screenshot of offset graph for given IP
- `GET /__health` - Health check endpoint

Example usage:
```bash
curl http://localhost:8000/image/offset/216.239.35.12 -o screenshot.png
```

## Environment Variables

- `upstream_base`: Required base URL for NTP Pool (e.g., https://www.ntppool.org/)
- `FASTLY_IPS`: Optional path to Fastly IP ranges file for CDN trust configuration
- `NETWORK_IDLE_DURATION`: Optional duration to wait for network idle (e.g., "1s", "500ms"). Default: 1s
- `LOADING_TIMEOUT`: Optional total timeout for page loading in seconds. Default: 10 seconds

## CI/CD

Uses Woodpecker CI (.woodpecker.yaml) with:
- Go 1.27 for testing and building
- `go mod vendor` in CI before the Docker build; the Dockerfile builds with `-mod=vendor`, so run `go mod vendor` before a local `docker build`
- Kaniko for Docker image building
- Harbor registry for image storage (branch, sha, build number and semver tags)
