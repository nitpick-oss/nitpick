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
		return
	}
	resp, err := upstreamClient(cl.route.AllowPrivate).Do(req)
	if err != nil {
		c.store.fail("call the provider", err)
		c.giveBack(cl)
		openAIError(w, http.StatusBadGateway, "server_error", "provider_unreachable", "the gateway could not reach the provider")
		return
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		answer, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
		c.giveBack(cl)
		c.passUpstreamError(w, resp.StatusCode, resp.Header.Get("Retry-After"), answer)
		return
	}

	rc := http.NewResponseController(w)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	var seen *usageBody
	var cost Money
	var source, outcome string
	var u Usage
	warned := false
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 0, 64<<10), maxStreamLine)
	for sc.Scan() {
		line := sc.Bytes()
		if rest, ok := bytes.CutPrefix(line, []byte("data: ")); ok && seen == nil && bytes.Contains(rest, []byte(`"usage"`)) {
			var chunk struct {
				Usage *usageBody `json:"usage"`
			}
			if json.Unmarshal(rest, &chunk) == nil && chunk.Usage != nil {
				seen = chunk.Usage
				u, cost, source, outcome = c.priced(cl, seen)
				line = append([]byte("data: "), withCost(rest, cost)...)
			}
		}
		c.extendWriteDeadline(rc, &warned)
		if _, err := w.Write(append(line, '\n')); err != nil {
			break
		}
		if len(line) == 0 {
			_ = rc.Flush()
		}
	}
	// The scanner stops on a provider that broke its stream, and on a chunk over the line limit, as it does
	// on a clean end, and only its error says which. A broken stream is logged and the caller is told, in
	// the form an OpenAI-compatible client reads an error from a stream, so it does not take a short answer
	// for a finished one. A caller that hung up cancels the request, which also ends the scan with an error:
	// that is no fault of the provider's, and there is no one left to tell.
	if err := sc.Err(); err != nil && r.Context().Err() == nil {
		c.store.fail("read the provider's stream", err)
		_, _ = w.Write([]byte("data: {\"error\":{\"message\":\"the provider's stream broke before it finished\",\"type\":\"server_error\",\"code\":\"provider_stream_error\"}}\n\n"))
	}
	_ = rc.Flush()
	if seen == nil {
		// No usage arrived: the provider ignored the request for it, or the stream was cut. The call
		// may have been billed in part, so it is charged its reservation and the row says it was a guess.
		c.settle(cl, Usage{}, cl.hold.Amount, SourceNone, OutcomeEstimated)
		return
	}
	c.settle(cl, u, cost, source, outcome)
}
