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
	// Default to 8 seconds if not specified or invalid
	return 8 * time.Second
}

// waitForNetworkIdle waits until network activity subsides for the specified duration
func waitForNetworkIdle(ctx context.Context, idleDuration time.Duration) error {
	var mu sync.Mutex
	var lastRequestTime time.Time
	requestActive := false
	requestCount := 0
	finishedCount := 0

	log := logger.FromContext(ctx)
	startTime := time.Now()

	// Listen for network events
	chromedp.ListenTarget(ctx, func(ev interface{}) {
		mu.Lock()
		defer mu.Unlock()

		switch ev.(type) {
		case *network.EventRequestWillBeSent:
			requestActive = true
			requestCount++
			lastRequestTime = time.Now()
			log.DebugContext(ctx, "network request started",
				"total_requests", requestCount,
				"elapsed", time.Since(startTime))
		case *network.EventLoadingFinished, *network.EventLoadingFailed:
			finishedCount++
			lastRequestTime = time.Now()
			log.DebugContext(ctx, "network request finished",
				"finished_requests", finishedCount,
				"total_requests", requestCount,
				"elapsed", time.Since(startTime))
		}
	})

	// Wait for network to become idle
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()

	log.InfoContext(ctx, "network idle detection started",
		"idle_duration", idleDuration)

	for {
		select {
		case <-ctx.Done():
			mu.Lock()
			elapsed := time.Since(startTime)
			log.InfoContext(ctx, "network idle detection cancelled",
				"reason", ctx.Err(),
				"elapsed", elapsed,
				"requests_seen", requestCount,
				"requests_finished", finishedCount)
			mu.Unlock()
			return ctx.Err()
		case <-ticker.C:
			mu.Lock()
			if requestActive && time.Since(lastRequestTime) > idleDuration {
				elapsed := time.Since(startTime)
				log.InfoContext(ctx, "network idle detected",
					"elapsed", elapsed,
					"requests_seen", requestCount,
					"requests_finished", finishedCount,
					"time_since_last_request", time.Since(lastRequestTime))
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

	startTime := time.Now()
	_, spanLoad := tracing.Tracer().Start(
		reqCtx, "waitForPageLoad",
	)

	// Try network idle detection first (primary method)
	networkIdleDuration := getNetworkIdleDuration()
	log.InfoContext(reqCtx, "starting page load detection",
		"network_idle_duration", networkIdleDuration,
		"loading_timeout", loadingTimeout,
		"start_time", startTime)

	networkStart := time.Now()
	if err = waitForNetworkIdle(loadingCtx, networkIdleDuration); err != nil {
		networkDuration := time.Since(networkStart)
		log.InfoContext(reqCtx, "network idle detection failed",
			"err", err,
			"duration", networkDuration,
			"elapsed_total", time.Since(startTime))

		// Skip graph element validation when network idle fails
		// and proceed directly to screenshot
		log.InfoContext(reqCtx, "skipping graph validation, proceeding with screenshot")
	} else {
		networkDuration := time.Since(networkStart)
		log.InfoContext(reqCtx, "network idle detection succeeded",
			"network_duration", networkDuration,
			"elapsed_total", time.Since(startTime))

		// Debug: Check what elements exist on the page
		debugStart := time.Now()
		var pageInfo struct {
			Title    string   `json:"title"`
			Elements []string `json:"elements"`
			HasGraph bool     `json:"hasGraph"`
		}

		err = chromedp.Run(chromeCtx, chromedp.Evaluate(`
			(function() {
				const elements = Array.from(document.querySelectorAll('*[id]')).map(el => el.id);
				const graph = document.querySelector('#graph');
				return {
					title: document.title,
					elements: elements.slice(0, 20), // limit to first 20 IDs
					hasGraph: !!graph
				};
			})()
		`, &pageInfo))

		debugDuration := time.Since(debugStart)
		if err != nil {
			log.InfoContext(reqCtx, "page debug failed",
				"err", err,
				"debug_duration", debugDuration,
				"elapsed_total", time.Since(startTime))
		} else {
			log.InfoContext(reqCtx, "page debug info",
				"title", pageInfo.Title,
				"has_graph", pageInfo.HasGraph,
				"element_ids", pageInfo.Elements,
				"debug_duration", debugDuration,
				"elapsed_total", time.Since(startTime))
		}
	}

	spanLoad.End()

	// Always attempt screenshot regardless of loading detection results
	var buf []byte

	screenshotStart := time.Now()
	_, spanShot := tracing.Tracer().Start(
		reqCtx, "chromedp.Screenshot",
	)

	log.InfoContext(reqCtx, "attempting screenshot",
		"elapsed_total", time.Since(startTime))

	// Try different screenshot strategies - use the actual selectors that exist
	selectors := []string{".chart-container", "svg", "#graph", "body"}

	var lastErr error
	for i, selector := range selectors {
		attemptStart := time.Now()
		log.InfoContext(reqCtx, "trying screenshot selector",
			"selector", selector,
			"attempt", i+1,
			"elapsed_total", time.Since(startTime))

		err = chromedp.Run(chromeCtx, chromedp.Tasks{
			chromedp.Screenshot(selector, &buf, chromedp.NodeVisible),
		})

		attemptDuration := time.Since(attemptStart)
		if err == nil {
			log.InfoContext(reqCtx, "screenshot successful with selector",
				"selector", selector,
				"attempt", i+1,
				"attempt_duration", attemptDuration,
				"buffer_size", len(buf))
			break
		} else {
			log.InfoContext(reqCtx, "screenshot failed with selector",
				"selector", selector,
				"attempt", i+1,
				"err", err,
				"attempt_duration", attemptDuration)
			lastErr = err
		}
	}

	if err != nil {
		screenshotDuration := time.Since(screenshotStart)
		log.ErrorContext(reqCtx, "all screenshot attempts failed",
			"last_err", lastErr,
			"screenshot_duration", screenshotDuration,
			"elapsed_total", time.Since(startTime))
		spanShot.RecordError(lastErr)
		spanShot.End()
		return nil, lastErr
	}

	screenshotDuration := time.Since(screenshotStart)
	totalDuration := time.Since(startTime)
	log.InfoContext(reqCtx, "screenshot successful",
		"screenshot_duration", screenshotDuration,
		"total_duration", totalDuration,
		"buffer_size", len(buf))
	spanShot.End()

	return buf, nil
}
