package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/labstack/echo/v4"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"

	"go.ntppool.org/common/logger"
	"go.ntppool.org/common/tracing"
)

func offsetHandler(mainCtx context.Context, upstream string) func(echo.Context) error {
	return func(c echo.Context) error {
		ctx := c.Request().Context()
		log := logger.FromContext(ctx)
		span := trace.SpanFromContext(ctx)

		ipStr := c.Param("ip")
		log.InfoContext(ctx, "offsetHandler", "ip", ipStr)

		buf, err := takeScreenshot(mainCtx, ctx, upstream, ipStr)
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

		return c.Blob(200, "image/png", buf)
	}
}

var propagator = propagation.TraceContext{}

// getNetworkIdleDuration returns the network idle duration from environment variable or default
func getNetworkIdleDuration() time.Duration {
	if durStr := os.Getenv("NETWORK_IDLE_DURATION"); durStr != "" {
		if dur, err := time.ParseDuration(durStr); err == nil {
			return dur
		}
	}
	// Default to 1 second if not specified or invalid
	return 1 * time.Second
}

// getLoadingTimeout returns the total loading timeout from environment variable or default
func getLoadingTimeout() time.Duration {
	if timeoutStr := os.Getenv("LOADING_TIMEOUT"); timeoutStr != "" {
		if seconds, err := strconv.Atoi(timeoutStr); err == nil && seconds > 0 {
			return time.Duration(seconds) * time.Second
		}
	}
	// Default to 10 seconds if not specified or invalid
	return 10 * time.Second
}

// waitForNetworkIdle waits until network activity subsides for the specified duration
func waitForNetworkIdle(ctx context.Context, idleDuration time.Duration) error {
	var mu sync.Mutex
	var lastRequestTime time.Time
	requestActive := false

	// Listen for network events
	chromedp.ListenTarget(ctx, func(ev interface{}) {
		mu.Lock()
		defer mu.Unlock()

		switch ev.(type) {
		case *network.EventRequestWillBeSent:
			requestActive = true
			lastRequestTime = time.Now()
		case *network.EventLoadingFinished, *network.EventLoadingFailed:
			lastRequestTime = time.Now()
		}
	})

	// Wait for network to become idle
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			mu.Lock()
			if requestActive && time.Since(lastRequestTime) > idleDuration {
				mu.Unlock()
				return nil
			}
			mu.Unlock()
		}
	}
}

// waitForGraphElement waits for the graph element to be present and have content
func waitForGraphElement(ctx context.Context) error {
	// First wait for the graph element to be visible
	if err := chromedp.Run(ctx, chromedp.WaitVisible("#graph", chromedp.NodeVisible)); err != nil {
		return err
	}

	// Then check if it has content using polling
	timeout := time.After(5 * time.Second)
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timeout:
			return fmt.Errorf("timeout waiting for graph content")
		case <-ticker.C:
			var hasContent bool
			err := chromedp.Run(ctx, chromedp.Evaluate(`
				(function() {
					const graph = document.querySelector('#graph');
					return graph && (graph.children.length > 0 || graph.innerHTML.trim().length > 0);
				})()
			`, &hasContent))
			if err != nil {
				return err
			}
			if hasContent {
				return nil
			}
		}
	}
}

func takeScreenshot(mainCtx, reqCtx context.Context, upstream, ip string) ([]byte, error) {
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

	chromeCtx, timeoutCancel := context.WithTimeout(chromeCtx, 15*time.Second)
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
		return nil, err
	}
	if resp.Status != 200 {
		if resp.Status == 404 {
			spanRun.End()
			return nil, &httpErr{status: 404}
		}
		err := fmt.Errorf("response status %d", resp.Status)
		spanRun.RecordError(err)
		log.WarnContext(reqCtx, "invalid response status", "status", resp.Status, "url", url)
		spanRun.End()
		return nil, err
	}
	spanRun.End()

	// Wait for page to finish loading using network idle detection
	loadingTimeout := getLoadingTimeout()
	loadingCtx, loadCancel := context.WithTimeout(chromeCtx, loadingTimeout)
	defer loadCancel()

	_, spanLoad := tracing.Tracer().Start(
		reqCtx, "waitForPageLoad",
	)

	// Try network idle detection first (primary method)
	networkIdleDuration := getNetworkIdleDuration()
	log.DebugContext(reqCtx, "waiting for network idle", "duration", networkIdleDuration, "total_timeout", loadingTimeout)

	if err = waitForNetworkIdle(loadingCtx, networkIdleDuration); err != nil {
		log.WarnContext(reqCtx, "network idle detection failed, trying graph element validation", "err", err)

		// Fallback to graph element validation
		if err = waitForGraphElement(loadingCtx); err != nil {
			log.WarnContext(reqCtx, "graph element validation failed, taking screenshot anyway", "err", err)
			spanLoad.RecordError(err)
			// Don't return the error; continue with screenshot as fallback
		} else {
			log.DebugContext(reqCtx, "graph element validation succeeded")
		}
	} else {
		log.DebugContext(reqCtx, "network idle detection succeeded")

		// Also validate graph element is present after network idle
		if err = waitForGraphElement(loadingCtx); err != nil {
			log.WarnContext(reqCtx, "graph element not ready after network idle, taking screenshot anyway", "err", err)
			spanLoad.RecordError(err)
		}
	}

	spanLoad.End()

	// capture screenshot of an element
	var buf []byte

	_, spanShot := tracing.Tracer().Start(
		reqCtx, "chromedp.Screenshot",
	)
	if err = chromedp.Run(chromeCtx, chromedp.Tasks{
		chromedp.Screenshot(`#graph`, &buf, chromedp.NodeVisible),
	}); err != nil {
		log.ErrorContext(reqCtx, "screenshot", "err", err)
		spanShot.RecordError(err)
		spanShot.End()
		return nil, err
	}
	spanShot.End()

	return buf, nil
}
