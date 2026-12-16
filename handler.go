package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/labstack/echo/v4"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"

	"go.ntppool.org/common/logger"
	"go.ntppool.org/common/tracing"
)

// offsetHandler serves screenshots; a non-nil sem limits how many are
// taken at once (its capacity), the rest wait for a free slot. A nil
// sem means no limit.
func offsetHandler(mainCtx context.Context, upstream string, sem chan struct{}) func(echo.Context) error {
	return func(c echo.Context) error {
		ctx := c.Request().Context()
		log := logger.FromContext(ctx)
		span := trace.SpanFromContext(ctx)

		ipStr := c.Param("ip")
		log.InfoContext(ctx, "offsetHandler", "ip", ipStr)

		if sem != nil {
			queued := time.Now()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				// the client went away while waiting; nobody to send an image to
				return ctx.Err()
			}
			if wait := time.Since(queued); wait > 100*time.Millisecond {
				log.InfoContext(ctx, "waited for a free screenshot slot", "ip", ipStr, "wait", wait)
			}
			span.SetAttributes(attribute.Int64("screenshot.queue_wait_ms", time.Since(queued).Milliseconds()))
		}

		buf, status, err := takeScreenshot(mainCtx, ctx, upstream, ipStr)
		if err != nil {
			var hErr *httpErr
			if errors.As(err, &hErr) {
				if hErr.status == 404 {
					return c.String(404, "Not found")
				}
			}
			return c.String(500, err.Error())
		}

		if len(buf) == 0 {
			span.RecordError(fmt.Errorf("empty response"))
			return c.String(http.StatusBadGateway, "empty response")
		}

		c.Response().Header().Set("X-Chart-Status", status)
		if status != chartStatusLoaded {
			// still return the image, but don't let a spinner or
			// error image be cached; the next request can try again
			c.Response().Header().Set("Cache-Control", "no-store")
			log.WarnContext(ctx, "chart not rendered, returning screenshot anyway", "ip", ipStr, "status", status)
		}

		return c.Blob(200, "image/png", buf)
	}
}

const (
	// overall time budget for one screenshot (navigate, render, capture)
	screenshotTimeout = 25 * time.Second
	// how long to wait for the chart data to load and render; the
	// chart component retries the data fetch with 1s+2s backoff
	renderTimeout = 12 * time.Second

	chartStatusLoaded  = "loaded"
	chartStatusError   = "error"
	chartStatusTimeout = "timeout"
)

// chartStateJS returns "loaded" once the <ntp-server-chart> web
// component has fetched its data and drawn the SVG, "error" if the
// component gave up, and false while it is still loading.
const chartStateJS = `(() => {
	const c = document.querySelector('ntp-server-chart');
	if (!c) return false;
	if (c.hasError) return 'error';
	if (c.data && !c.isLoading && c.querySelector('.chart-container svg')
		&& !c.querySelector('.chart-loading')) return 'loaded';
	return false;
})()`

// waitFrameJS resolves after the next paint
const waitFrameJS = `new Promise(r => requestAnimationFrame(() => requestAnimationFrame(() => r(true))))`

var propagator = propagation.TraceContext{}

func takeScreenshot(mainCtx, reqCtx context.Context, upstream, ip string) ([]byte, string, error) {
	log := logger.Setup()
	reqCtx, span := tracing.Tracer().Start(
		reqCtx, "takeScreenshot",
	)
	defer span.End()

	chromeCtx, cancel := chromedp.NewContext(
		mainCtx,
		// chromedp.WithDebugf(log.Printf),
	)
	defer cancel() // this will close the tab

	chromeCtx, timeoutCancel := context.WithTimeout(chromeCtx, screenshotTimeout)
	defer timeoutCancel()

	url := fmt.Sprintf("%s/scores/%s?graph_only=1", upstream, ip)

	log.DebugContext(chromeCtx, "url to load", "url", url)

	viewX := 233
	viewY := 501

	chromedp.EmulateReset()
	// retina / hidpi / 2x screenshot
	// emulateOpts := chromedp.EmulateScale(2)

	traceMap := make(propagation.MapCarrier)
	propagator.Inject(reqCtx, traceMap)

	networkHeaders := network.Headers{}
	for k, v := range traceMap {
		networkHeaders[k] = v
		log.DebugContext(reqCtx, "network header", "k", k, "v", v)
	}

	_, spanRun := tracing.Tracer().Start(
		reqCtx, "chromedp.RunResponse",
		trace.WithAttributes(attribute.String("url", url)),
	)
	resp, err := chromedp.RunResponse(chromeCtx, chromedp.Tasks{
		network.Enable(),
		network.SetExtraHTTPHeaders(networkHeaders),
		chromedp.Navigate(url),
		chromedp.EmulateViewport(int64(viewY), int64(viewX)), // emulateOpts),
	})
	if err != nil {
		spanRun.RecordError(err)
		spanRun.End()
		return nil, "", err
	}
	if resp.Status != 200 {
		if resp.Status == 404 {
			spanRun.End()
			return nil, "", &httpErr{status: 404}
		}
		err := fmt.Errorf("response status %d", resp.Status)
		spanRun.RecordError(err)
		log.WarnContext(reqCtx, "invalid response status", "status", resp.Status, "url", url)
		spanRun.End()
		return nil, "", err
	}
	spanRun.End()

	// wait for the chart component to load its data and render
	_, spanLoad := tracing.Tracer().Start(
		reqCtx, "chromedp.WaitRendered",
	)
	status := chartStatusTimeout
	var state string
	err = chromedp.Run(chromeCtx, chromedp.Poll(chartStateJS, &state,
		chromedp.WithPollingInterval(100*time.Millisecond),
		chromedp.WithPollingTimeout(renderTimeout),
	))
	switch {
	case err == nil && state == chartStatusLoaded:
		status = chartStatusLoaded
		// let layout and paint finish before capturing
		var painted bool
		if err := chromedp.Run(chromeCtx, chromedp.Evaluate(waitFrameJS, &painted,
			func(p *runtime.EvaluateParams) *runtime.EvaluateParams {
				return p.WithAwaitPromise(true)
			},
		)); err != nil {
			log.WarnContext(reqCtx, "waiting for paint", "err", err)
		}
	case err == nil && state == chartStatusError:
		status = chartStatusError
		spanLoad.RecordError(fmt.Errorf("chart reported an error"))
	case err != nil:
		// don't return the error; take a screenshot of whatever
		// is there and continue ...
		log.WarnContext(reqCtx, "waiting for chart to render", "err", err)
		spanLoad.RecordError(err)
	}
	spanLoad.SetAttributes(attribute.String("chart.status", status))
	spanLoad.End()

	// capture screenshot of an element
	var buf []byte

	_, spanShot := tracing.Tracer().Start(
		reqCtx, "chromedp.Screenshot",
	)
	if err = chromedp.Run(chromeCtx, chromedp.Tasks{
		// the custom element is display:inline; the block-level
		// container inside it holds the chart (or the loading/error message)
		chromedp.Screenshot(`ntp-server-chart .chart-container`, &buf, chromedp.NodeVisible, chromedp.ByQuery),
	}); err != nil {
		log.ErrorContext(reqCtx, "screenshot", "err", err)
		spanShot.RecordError(err)
		spanShot.End()
		return nil, status, err
	}
	spanShot.End()

	return buf, status, nil
}
