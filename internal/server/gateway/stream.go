package gateway

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"time"
)

// streamIdle is how long the gateway waits for the next piece of a streamed answer before it gives
// up on the provider. The write deadline of the whole response is moved forward by the same amount
// on every piece, because the server's own deadline bounds a response and a stream is a long one.
const streamIdle = 2 * time.Minute

// maxStreamLine bounds one line of a stream, which is one JSON chunk.
const maxStreamLine = 1 << 20

// keepAlive is how long a stream may be quiet before the gateway sends a comment line. A model that
// reasons before it answers sends nothing for minutes, and a proxy in front of the server closes a
// response that has been silent for its own limit (Cloudflare's is about 100 seconds). A comment is
// ignored by every SSE reader, so it holds the connection open without being an answer. It is a
// variable so a test can shorten it.
var keepAlive = 15 * time.Second

// keepAliveLine is the comment sent in a quiet stream.
const keepAliveLine = ": keepalive\n\n"

// streamCall passes a streamed answer through as it comes. The final chunk carries the usage,
// which is asked for on every stream; the gateway adds the cost it charged to that chunk and
// settles when the stream ends. A stream that ends without usage is charged its reservation.
func (c *Component) streamCall(w http.ResponseWriter, r *http.Request, cl *call, key string) {
	ctx, cancel := context.WithTimeout(r.Context(), callTimeout)
	defer cancel()
	req, err := c.upstreamRequest(ctx, cl, key)
	if err != nil {
		c.store.fail("build an upstream request", err)
		c.giveBack(cl)
		openAIError(w, http.StatusInternalServerError, "server_error", "gateway_error", "the gateway could not build the request")
		c.endSpan(cl, http.StatusInternalServerError, "gateway_error", nil, err)
		return
	}
	resp, err := upstreamClient(cl.route.AllowPrivate).Do(req)
	if err != nil {
		c.store.fail("call the provider", err)
		c.giveBack(cl)
		openAIError(w, http.StatusBadGateway, "server_error", "provider_unreachable", "the gateway could not reach the provider")
		c.endSpan(cl, http.StatusBadGateway, "provider_unreachable", nil, err)
		return
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		answer, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
		c.giveBack(cl)
		status, code := c.passUpstreamError(w, resp.StatusCode, resp.Header.Get("Retry-After"), answer)
		c.endSpan(cl, status, code, nil, errUpstream)
		return
	}

	rc := http.NewResponseController(w)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	// The headers go out now. Without this a stream whose model is still reasoning has told the
	// proxy in front of the server nothing, and it gives up before the first chunk.
	_ = rc.Flush()

	var seen *usageBody
	var cost Money
	var source, outcome string
	var u Usage
	warned := false
	capturing := c.tracer != nil && c.tracer.CapturesContent()

	// The provider's lines are read apart from the writing, so a quiet provider can be told apart from a
	// slow client and the caller can be sent a comment while it waits.
	lines := make(chan []byte)
	scanned := make(chan error, 1)
	// stop ends the reader when the loop below has left, whatever the reason. The reader does not stop
	// on the request's context: a call that timed out would then end with nothing in `scanned`, and the
	// loop would take the cut for a clean end. Its read fails on a timed-out request, and that error
	// is what is reported.
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		defer close(lines)
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(make([]byte, 0, 64<<10), maxStreamLine)
		for sc.Scan() {
			select {
			case lines <- append([]byte(nil), sc.Bytes()...):
			case <-stop:
				return
			}
		}
		scanned <- sc.Err()
	}()
	beat := time.NewTicker(keepAlive)
	defer beat.Stop()

feed:
	for {
		select {
		case line, open := <-lines:
			if !open {
				break feed
			}
			if rest, ok := sseData(line); ok {
				delta, model, reason := streamChunkMeta(rest)
				if model != "" {
					cl.respModel = model
				}
				if reason != "" {
					cl.finishReason = reason
				}
				if delta != "" {
					cl.sp.firstToken()
					if capturing {
						cl.capture(delta)
					}
				}
				if bytes.Contains(rest, []byte(`"usage"`)) {
					var chunk struct {
						Usage *usageBody `json:"usage"`
					}
					if json.Unmarshal(rest, &chunk) == nil && chunk.Usage != nil && (seen == nil || hasUsageData(*chunk.Usage)) {
						seen = chunk.Usage
						u, cost, source, outcome = c.priced(cl, seen)
						line = append([]byte("data: "), withCost(rest, cost)...)
					}
				}
			}
			c.extendWriteDeadline(rc, &warned)
			if _, err := w.Write(append(line, '\n')); err != nil {
				break feed
			}
			if len(line) == 0 {
				_ = rc.Flush()
			}
			beat.Reset(keepAlive)
		case <-beat.C:
			c.extendWriteDeadline(rc, &warned)
			if _, err := io.WriteString(w, keepAliveLine); err != nil {
				break feed
			}
			_ = rc.Flush()
		}
	}
	var scanErr error
	select {
	case scanErr = <-scanned:
	default:
	}
	// The scanner stops on a provider that broke its stream, and on a chunk over the line limit, as it
	// does on a clean end, and only its error says which. A broken stream is logged and the caller is
	// told, in the form an OpenAI-compatible client reads an error from a stream, so it does not take a
	// short answer for a finished one. A caller that hung up cancels the request, which also ends the
	// scan with an error: that is no fault of the provider's, and there is no one left to tell.
	var spanErr error
	if scanErr != nil {
		spanErr = scanErr
	}
	if scanErr != nil && r.Context().Err() == nil {
		c.store.fail("read the provider's stream", scanErr)
		_, _ = w.Write([]byte("data: {\"error\":{\"message\":\"the provider's stream broke before it finished\",\"type\":\"server_error\",\"code\":\"provider_stream_error\"}}\n\n"))
	}
	_ = rc.Flush()
	if seen == nil {
		// No usage arrived: the provider ignored the request for it, or the stream was cut. The call
		// may have been billed in part, so it is charged its reservation and the row says it was a guess.
		paid := c.settle(cl, Usage{}, cl.hold.Amount, SourceNone, OutcomeEstimated)
		c.endSpan(cl, http.StatusOK, streamCode(spanErr), paid, spanErr)
		return
	}
	paid := c.settle(cl, u, cost, source, outcome)
	c.endSpan(cl, http.StatusOK, streamCode(spanErr), paid, spanErr)
}

// streamCode is the error code of a stream that broke after it began, and "" for a clean end.
func streamCode(err error) string {
	if err == nil {
		return ""
	}
	return "provider_stream_error"
}
